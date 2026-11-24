// Package epl rend un sous-ensemble minimal d'EPL2 (étiquettes Eltron/Zebra)
// en PNG : texte, codes-barres, QR, lignes et cadres.
package epl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/printpit/printpit/internal/render"
)

const (
	// maxParam borne toute valeur numérique lue : les calculs de géométrie
	// restent loin des débordements d'entiers.
	maxParam = 1 << 24
	// maxData borne les données d'un code-barres.
	maxData = 4096
	// maxListed borne le nombre de noms cités dans l'avertissement.
	maxListed = 20
	// maxName borne la longueur d'un nom de commande recopié dans le message.
	maxName = 16
)

// Renderer rend les documents EPL2, une page par commande P.
type Renderer struct{}

var _ render.Renderer = Renderer{}

// arg est un argument d'une commande : texte brut, ou chaîne entre guillemets.
type arg struct {
	val    string
	quoted bool
}

// command est une ligne EPL analysée : nom (lettres de tête) et arguments.
type command struct {
	name string
	args []arg
}

// label accumule le tampon d'image (commandes de dessin) et la taille.
type label struct {
	width, height int
	ops           []op
}

// Render lit le document, applique les commandes dans l'ordre et émet une page
// à chaque P. Les commandes inconnues ou mal formées sont ignorées et résumées
// par un *render.Warning renvoyé après l'émission des pages ; q/Q hors des
// plafonds de surface, eux, font échouer le rendu.
func (Renderer) Render(ctx context.Context, in render.Input, out render.Emitter) error {
	rc, err := in.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, render.MaxInput+1))
	if err != nil {
		return err
	}
	if len(data) > render.MaxInput {
		return errors.New("document EPL trop volumineux pour l'aperçu")
	}
	text := decodeText(data)

	dpi := render.LabelDPI(in.Printer)
	lbl := label{}
	lbl.width, lbl.height = defaultSize(in, dpi)

	// Listes plafonnées à maxListed noms (mémoire bornée) ; truncated mémorise
	// qu'il y en avait davantage.
	var ignored, adjusted []string
	truncated := false
	record := func(list *[]string, name string) {
		if slices.Contains(*list, name) {
			return
		}
		if len(*list) >= maxListed {
			truncated = true
			return
		}
		*list = append(*list, name)
	}
	ignore := func(name string) { record(&ignored, name) }
	pages := 0
	for line := range strings.SplitSeq(text, "\n") {
		if err := ctx.Err(); err != nil {
			return err
		}
		cmd, ok := parseLine(line)
		if !ok {
			continue
		}
		switch cmd.name {
		case "N":
			lbl.ops = lbl.ops[:0]
		case "q":
			if v, ok := intArg(cmd, 0); ok {
				lbl.width = v
			} else {
				ignore("q (invalide)")
			}
		case "Q":
			if v, ok := intArg(cmd, 0); ok {
				lbl.height = v
			} else {
				ignore("Q (invalide)")
			}
		case "P":
			if err := checkSize(lbl.width, lbl.height); err != nil {
				return err
			}
			img := lbl.draw(ctx)
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := out.Image(img); err != nil {
				return err
			}
			pages++
			lbl.ops = lbl.ops[:0]
		default:
			o, known, valid, note := buildOp(cmd)
			if note != "" {
				record(&adjusted, note)
			}
			switch {
			case !known:
				ignore(cmd.name)
			case !valid:
				ignore(cmd.name + " (invalide)")
			default:
				lbl.ops = append(lbl.ops, o)
			}
		}
	}
	if pages == 0 {
		return errors.New("EPL : aucune étiquette imprimée (commande P absente)")
	}
	var parts []string
	if len(ignored) > 0 {
		parts = append(parts, "commandes ignorées : "+strings.Join(ignored, ", "))
	}
	if len(adjusted) > 0 {
		parts = append(parts, "valeurs corrigées : "+strings.Join(adjusted, ", "))
	}
	if len(parts) == 0 {
		return nil
	}
	msg := strings.Join(parts, " ; ")
	if truncated {
		msg += " …"
	}
	return &render.Warning{Msg: msg}
}

// decodeText lit les octets comme de l'UTF-8, ou comme du Latin-1 à défaut.
func decodeText(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var b strings.Builder
	b.Grow(len(data) * 2)
	for _, c := range data {
		b.WriteRune(rune(c))
	}
	return b.String()
}

// defaultSize : média par défaut du profil à la résolution du profil
// (points = mm × dpi / 25,4) ; 4×6 pouces sans média.
func defaultSize(in render.Input, dpi int) (w, h int) {
	wmm, hmm := render.LabelMedia(in.Printer)
	if wmm == 0 {
		return 4 * dpi, 6 * dpi
	}
	return int(math.Round(wmm * float64(dpi) / 25.4)), int(math.Round(hmm * float64(dpi) / 25.4))
}

func checkSize(w, h int) error {
	if w < 1 || h < 1 || render.LabelTooLarge(float64(w), float64(h)) {
		return fmt.Errorf("EPL : étiquette de %d×%d points trop grande ou invalide pour l'aperçu", w, h)
	}
	return nil
}

// parseLine découpe une ligne : le nom est la suite de lettres de tête (A, LO,
// GG…), le reste est découpé en arguments à la virgule, hors guillemets.
func parseLine(line string) (command, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return command{}, false
	}
	i := 0
	for i < len(line) && (line[i] >= 'a' && line[i] <= 'z' || line[i] >= 'A' && line[i] <= 'Z') {
		i++
	}
	if i == 0 {
		// Ligne sans lettre de tête : nom = premier caractère.
		r, _ := utf8.DecodeRuneInString(line)
		if !unicode.IsPrint(r) {
			r = '?' // jamais de caractère de contrôle dans renderError
		}
		return command{name: string(r)}, true
	}
	name, rest := line[:min(i, maxName)], line[i:]
	return command{name: name, args: splitArgs(rest)}, true
}

// splitArgs découpe à la virgule hors guillemets ; \" et \\ s'échappent dans
// une chaîne.
func splitArgs(s string) []arg {
	var args []arg
	var cur strings.Builder
	quoted, inQuote := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQuote && c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\'):
			i++
			cur.WriteByte(s[i])
		case c == '"':
			inQuote = !inQuote
			quoted = true
		case c == ',' && !inQuote:
			args = append(args, finishArg(cur.String(), quoted))
			cur.Reset()
			quoted = false
		default:
			cur.WriteByte(c)
		}
	}
	return append(args, finishArg(cur.String(), quoted))
}

func finishArg(v string, quoted bool) arg {
	if !quoted {
		v = strings.TrimSpace(v)
	}
	return arg{val: v, quoted: quoted}
}

// intArg lit l'argument i comme entier borné à ±maxParam.
func intArg(c command, i int) (int, bool) {
	if i >= len(c.args) || c.args[i].quoted {
		return 0, false
	}
	n, err := strconv.Atoi(c.args[i].val)
	if err != nil {
		return 0, false
	}
	return min(max(n, -maxParam), maxParam), true
}

// ints lit les n premiers arguments comme entiers.
func ints(c command, n int) ([]int, bool) {
	v := make([]int, n)
	for i := range v {
		x, ok := intArg(c, i)
		if !ok {
			return nil, false
		}
		v[i] = x
	}
	return v, true
}
