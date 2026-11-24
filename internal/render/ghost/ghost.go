// Package ghost rend les travaux PostScript, PDF et PCL en PNG en pilotant
// Ghostscript (gs) et GhostPCL (gpcl6). Ces binaires ne sont présents que
// dans l'image printpit:full ; sans eux, aucun moteur n'est enregistré.
package ghost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/printpit/printpit/internal/render"
)

const (
	// workPrefix préfixe les dossiers de travail de <data>/tmp ; le store les
	// supprime au démarrage (arrêt brutal pendant un rendu).
	workPrefix = "ghost-"
	// maxStderr borne la sortie d'erreur conservée dans le message.
	maxStderr = 4 << 10
	// killGrace borne l'attente des tubes après le SIGKILL du groupe.
	killGrace = 2 * time.Second
	// defaultMaxPages est un garde-fou : il ne s'applique que si l'entrée
	// n'indique aucun plafond (la file renseigne toujours MaxPages).
	defaultMaxPages = 200
)

// Detect cherche gs et gpcl6 dans le PATH ; un chemin vide signale l'absence.
func Detect() (gs, gpcl6 string) {
	gs, _ = exec.LookPath("gs")
	gpcl6, _ = exec.LookPath("gpcl6")
	return gs, gpcl6
}

// Renderer rend un travail avec l'exécutable Bin (gs ou gpcl6).
type Renderer struct {
	Bin    string // chemin de l'exécutable
	TmpDir string // <data>/tmp : dossier parent des dossiers de travail
}

// Render copie le brut dans un dossier de travail dédié, lance le moteur dans
// son propre groupe de processus puis émet les pages dans l'ordre.
func (r Renderer) Render(ctx context.Context, in render.Input, out render.Emitter) error {
	if err := os.MkdirAll(r.TmpDir, 0o700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(r.TmpDir, workPrefix+"*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	src := filepath.Join(work, "input")
	if err := copyRaw(in, src); err != nil {
		return err
	}

	dpi := in.DPI
	if dpi <= 0 {
		dpi = 150
	}
	maxPages := in.MaxPages
	if maxPages <= 0 {
		maxPages = defaultMaxPages
	}
	// Une page de plus que le plafond : l'Emitter la refuse (ErrMaxPages) et
	// la file signale ainsi que le rendu est tronqué. Avec -dLastPage, gs
	// interprète quand même le reste du document : un document infini finit
	// au délai et le rendu est alors « failed » (comportement assumé).
	args := []string{
		"-dSAFER", "-dBATCH", "-dNOPAUSE", "-dQUIET",
		"-sDEVICE=png16m",
		"-r" + strconv.Itoa(dpi),
		"-dLastPage=" + strconv.Itoa(maxPages+1),
		"-sOutputFile=" + filepath.Join(work, "p-%05d.png"),
		src,
	}

	stderr := &limitedBuffer{max: maxStderr}
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = work
	// Fichiers temporaires du moteur dans le dossier de travail : supprimés
	// avec lui, même après un délai dépassé.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + work,
		"TMPDIR=" + work,
	}
	// gs écrit le détail de ses erreurs PostScript sur stdout, mêlé au texte
	// imprimé par le document : on ne garde de stdout que la fin à partir de
	// « Error: » (voir errorDetail).
	stdout := &limitedBuffer{max: maxStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr // seul le début de la sortie d'erreur est gardé (4 Kio)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Tue tout le groupe (gs peut lancer des enfants), pas seulement le père.
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = killGrace

	runErr := cmd.Run()
	// Un petit-fils qui aurait survécu au père en erreur est tué aussi.
	if (runErr != nil || ctx.Err() != nil) && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// ErrMaxPages est renvoyée telle quelle : la file la reconnaît.
	emitted, emitErr := emitPages(work, out)
	if emitErr != nil {
		return emitErr
	}
	if runErr != nil {
		msg := describe(runErr, errorDetail(stdout.String(), stderr.String()))
		if emitted == 0 {
			return errors.New(msg)
		}
		return &render.Warning{Msg: msg}
	}
	if emitted == 0 {
		return errors.New("le moteur n'a produit aucune page")
	}
	return nil
}

// emitPages émet les p-NNNNN.png dans l'ordre puis les supprime ; renvoie le
// nombre de pages émises.
func emitPages(work string, out render.Emitter) (int, error) {
	for n := 1; ; n++ {
		name := filepath.Join(work, fmt.Sprintf("p-%05d.png", n))
		f, err := os.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			return n - 1, nil
		}
		if err != nil {
			return n - 1, err
		}
		err = out.PNG(f)
		_ = f.Close()
		_ = os.Remove(name)
		if err != nil {
			return n - 1, err
		}
	}
}

// copyRaw copie le brut dans dst (jamais d'écriture dans le brut lui-même).
func copyRaw(in render.Input, dst string) error {
	rc, err := in.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, rc); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// describe compose le message d'erreur : code de sortie et fin de la sortie du moteur.
func describe(runErr error, output string) string {
	msg := fmt.Sprintf("le moteur de rendu a échoué : %v", runErr)
	if out := strings.TrimSpace(output); out != "" {
		msg += " : " + out
	}
	return msg
}

// errorDetail extrait le message d'erreur : stdout à partir de « Error: » (le
// texte imprimé avant est écarté), puis stderr.
func errorDetail(stdout, stderr string) string {
	if i := strings.Index(stdout, "Error:"); i >= 0 {
		stdout = stdout[i:]
	} else {
		stdout = ""
	}
	return strings.TrimSpace(stdout + "\n" + stderr)
}

// limitedBuffer conserve au plus max octets (les premiers) et jette le reste.
type limitedBuffer struct {
	max int
	buf bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return strings.ToValidUTF8(b.buf.String(), "") }
