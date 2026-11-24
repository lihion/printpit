package ghost_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/render"
	"github.com/printpit/printpit/internal/render/ghost"
)

// collector est un Emitter qui mémorise les pages PNG reçues.
type collector struct {
	pages [][]byte
	max   int // 0 = illimité
}

func (c *collector) Image(image.Image) error { return errors.New("inutilisé") }

func (c *collector) PNG(r io.Reader) error {
	if c.max > 0 && len(c.pages) >= c.max {
		return render.ErrMaxPages
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	c.pages = append(c.pages, b)
	return nil
}

// bin renvoie le chemin d'un exécutable ou saute le test s'il est absent.
func bin(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s absent : test exécuté dans l'image full", name)
	}
	return p
}

func input(raw string, maxPages int) render.Input {
	return render.Input{
		Open:     func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(raw)), nil },
		DPI:      72,
		MaxPages: maxPages,
	}
}

func newRenderer(t *testing.T, name string) (ghost.Renderer, string) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "tmp")
	require.NoError(t, os.MkdirAll(tmp, 0o700))
	return ghost.Renderer{Bin: bin(t, name), TmpDir: tmp}, tmp
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "aucun fichier temporaire restant")
}

func psPages(n int) string {
	var b strings.Builder
	b.WriteString("%!PS\n<< /PageSize [200 100] >> setpagedevice\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "0 0 1 setrgbcolor 0 0 %d 100 rectfill showpage\n", i*10)
	}
	return b.String()
}

func TestGhostscriptPS(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	c := &collector{}
	require.NoError(t, r.Render(context.Background(), input(psPages(2), 200), c))
	require.Len(t, c.pages, 2)
	img, err := png.Decode(bytes.NewReader(c.pages[0]))
	require.NoError(t, err)
	assert.Equal(t, 200, img.Bounds().Dx(), "200 pt à 72 dpi")
	assertEmpty(t, tmp)
}

func TestGhostscriptPDF(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	// PDF minimal d'une page, xref reconstruite par gs.
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 100]>>endobj\n" +
		"trailer<</Root 1 0 R>>\n%%EOF\n"
	c := &collector{}
	err := r.Render(context.Background(), input(pdf, 200), c)
	var warn *render.Warning
	if err != nil {
		require.ErrorAs(t, err, &warn, "seul un avertissement est toléré")
	}
	require.Len(t, c.pages, 1)
	assertEmpty(t, tmp)
}

func TestGhostPCL(t *testing.T) {
	r, tmp := newRenderer(t, "gpcl6")
	// PCL minimal : réinitialisation, texte, saut de page.
	c := &collector{}
	require.NoError(t, r.Render(context.Background(), input("\x1bE\x1b&l0OBonjour Printpit\r\n\x0c\x1bE", 200), c))
	require.Len(t, c.pages, 1)
	_, err := png.Decode(bytes.NewReader(c.pages[0]))
	require.NoError(t, err)
	assertEmpty(t, tmp)
}

func TestGhostscriptTimeoutKills(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("pgrep absent : vérification des processus impossible")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	err := r.Render(ctx, input("%!PS\n{ } loop\n", 200), &collector{})
	require.Error(t, err)
	assert.Less(t, time.Since(start), 10*time.Second)
	// Aucun gs ne doit survivre : le groupe de processus a été tué.
	require.Eventually(t, func() bool {
		return exec.Command("pgrep", "-f", tmp).Run() != nil
	}, 3*time.Second, 100*time.Millisecond, "processus gs restant")
	assertEmpty(t, tmp)
}

func TestGhostscriptMaxPages(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	c := &collector{max: 3}
	err := r.Render(context.Background(), input(psPages(20), 3), c)
	require.ErrorIs(t, err, render.ErrMaxPages)
	assert.Len(t, c.pages, 3)
	assertEmpty(t, tmp)
}

func TestGhostscriptLastPageLimitsOutput(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	// Collecteur sans plafond : seul -dLastPage borne la production (MaxPages+1).
	c := &collector{}
	require.NoError(t, r.Render(context.Background(), input(psPages(20), 3), c))
	assert.Len(t, c.pages, 4)
	assertEmpty(t, tmp)
}

func TestGhostscriptSafer(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	ps := "%!PS\n/Helvetica findfont 12 scalefont setfont\n" +
		"(/etc/passwd) (r) file 100 string readline pop 10 50 moveto show showpage\n"
	c := &collector{}
	err := r.Render(context.Background(), input(ps, 200), c)
	require.Error(t, err)
	assert.Empty(t, c.pages)
	assert.NotContains(t, err.Error(), "root:")
	assert.Contains(t, err.Error(), "invalidfileaccess")
	assertEmpty(t, tmp)
}

func TestGhostscriptGarbage(t *testing.T) {
	r, tmp := newRenderer(t, "gs")
	c := &collector{}
	err := r.Render(context.Background(), input("%!PS\n"+strings.Repeat("\x00\xff garbage (", 500), 200), c)
	require.Error(t, err)
	assert.Empty(t, c.pages)
	assert.LessOrEqual(t, len(err.Error()), 5000, "sortie d'erreur bornée")
	assertEmpty(t, tmp)
}

func TestGhostscriptWarningWhenPagesProduced(t *testing.T) {
	r, _ := newRenderer(t, "gs")
	// Une page valide puis une erreur PostScript : pages émises + avertissement.
	c := &collector{}
	err := r.Render(context.Background(), input(psPages(1)+"nonexistentoperator\n", 200), c)
	var warn *render.Warning
	require.ErrorAs(t, err, &warn)
	assert.Len(t, c.pages, 1)
}

func TestDetectAbsent(t *testing.T) {
	t.Setenv("PATH", "")
	gs, gpcl6 := ghost.Detect()
	assert.Empty(t, gs)
	assert.Empty(t, gpcl6)
}

// Le moteur reçoit TMPDIR = son dossier de travail : ses fichiers
// temporaires sont supprimés avec lui, jamais laissés dans /tmp.
func TestGhostTmpdirIsWorkDir(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh absent")
	}
	dir := t.TempDir()
	var page bytes.Buffer
	require.NoError(t, png.Encode(&page, image.NewGray(image.Rect(0, 0, 2, 2))))
	pagePath := filepath.Join(dir, "page.png")
	require.NoError(t, os.WriteFile(pagePath, page.Bytes(), 0o600))
	seen := filepath.Join(dir, "tmpdir.txt")
	// Faux gs : note TMPDIR et son dossier courant, puis produit une page.
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n%%s' \"$TMPDIR\" \"$(pwd)\" > %q\ncp %q p-00001.png\n", seen, pagePath)
	fake := filepath.Join(dir, "gs")
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o700))

	tmp := filepath.Join(dir, "tmp")
	r := ghost.Renderer{Bin: fake, TmpDir: tmp}
	c := &collector{}
	require.NoError(t, r.Render(context.Background(), input("%!PS\n", 200), c))
	require.Len(t, c.pages, 1)

	b, err := os.ReadFile(seen)
	require.NoError(t, err)
	got := strings.SplitN(string(b), "\n", 2)
	require.Len(t, got, 2)
	assert.Equal(t, got[1], got[0], "TMPDIR = dossier de travail")
	assert.True(t, strings.HasPrefix(filepath.Base(got[0]), "ghost-"), "dossier ghost-* : %q", got[0])
	assertEmpty(t, tmp)
}
