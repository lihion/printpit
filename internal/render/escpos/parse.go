// Package escpos rend les flux ESC/POS (imprimantes de tickets) en PNG : une
// bande de la largeur du rouleau, un ticket par coupe GS V.
package escpos

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
	"golang.org/x/text/encoding/charmap"

	"github.com/printpit/printpit/internal/render"
)

// Octets de commande.
const (
	nul = 0x00
	ht  = 0x09
	lf  = 0x0a
	cr  = 0x0d
	dle = 0x10
	esc = 0x1b
	fs  = 0x1c
	gs  = 0x1d
)

const (
	// defaultSpacing est l'interligne par défaut (1/6 de pouce à 203 dpi).
	defaultSpacing = 30
	// defaultRollMM est la largeur de rouleau retenue sans média au profil.
	defaultRollMM = 80
	// marginMM est la marge non imprimable de chaque côté du rouleau.
	marginMM = 4
	// maxQRModule plafonne la taille d'un module QR (points).
	maxQRModule = 16
	// ctxEvery : ctx est consulté tous les ctxEvery octets consommés.
	ctxEvery = 4096
	// truncatedMsg signale un ticket coupé au plafond de hauteur.
	truncatedMsg = "ticket tronqué pour l'aperçu à 20000 points"
)

// codePages : pages de code sélectionnables par ESC t n.
var codePages = map[int]*charmap.Charmap{
	0:  charmap.CodePage437,
	2:  charmap.CodePage850,
	16: charmap.Windows1252,
	19: charmap.CodePage858,
}

// Renderer rend les flux ESC/POS, un ticket (page) par coupe GS V.
type Renderer struct{}

var _ render.Renderer = Renderer{}

// Render lit le flux, l'interprète et émet un ticket à chaque coupe, plus le
// ticket en cours en fin de flux s'il contient quelque chose. Les séquences
// inconnues, tronquées ou non rendues sont résumées par un *render.Warning
// renvoyé après l'émission des tickets.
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
		return errors.New("flux ESC/POS trop volumineux pour l'aperçu")
	}
	return newParser(data, tapeWidth(in)).run(ctx, out)
}

// tapeWidth : largeur imprimable du média par défaut à la résolution du
// profil, arrondie au multiple de 8 points (80 mm → 576, 58 mm → 384 à
// 203 dpi). Les rouleaux de 57/58 mm impriment 48 mm, les autres perdent
// marginMM de chaque côté.
func tapeWidth(in render.Input) int {
	wmm, _ := render.LabelMedia(in.Printer)
	if wmm <= 0 {
		wmm = defaultRollMM
	}
	printable := wmm - 2*marginMM
	if wmm >= 57 && wmm <= 58 {
		printable = 48
	}
	dots := math.Round(printable*float64(render.LabelDPI(in.Printer))/25.4/8) * 8
	return int(min(max(dots, 8), maxTapeWidth))
}

// parser interprète le flux et tient l'état de l'imprimante.
type parser struct {
	data []byte
	i    int

	tape    tape
	line    []item
	lineW   int
	st      style
	align   int // 0 gauche, 1 centre, 2 droite
	spacing int
	cp      *charmap.Charmap

	barHeight, barModule, hri int
	qrModule                  int
	qrLevel                   qr.ErrorCorrectionLevel
	qrData                    []byte
	qrCode                    barcode.Barcode // QR encodé, gardé jusqu'au prochain stockage

	pages int
	// Avertissements : séquences ignorées, tronquées, données non rendues.
	ignored, truncSeq, unrendered render.NameList
	tapeTruncated                 bool

	// ctx est le contexte du rendu ; halted : ctx annulé, plus rien n'est
	// dessiné et run s'arrête.
	ctx    context.Context
	halted bool

	onRune func(r rune) // crochet de test
}

func newParser(data []byte, width int) *parser {
	p := &parser{data: data, tape: tape{width: width}, ctx: context.Background()}
	p.reset()
	return p
}

// stopped indique si le rendu est annulé ; consulté avant chaque impression,
// coûteuse (lignes, images, codes-barres).
func (p *parser) stopped() bool {
	if !p.halted && p.ctx.Err() != nil {
		p.halted = true
	}
	return p.halted
}

// reset applique ESC @ : styles et réglages par défaut, ligne en attente
// abandonnée.
func (p *parser) reset() {
	p.st = style{magX: 1, magY: 1}
	p.align = 0
	p.spacing = defaultSpacing
	p.cp = codePages[0]
	p.barHeight, p.barModule, p.hri = 162, 3, 0
	p.qrModule, p.qrLevel, p.qrData, p.qrCode = 3, qr.M, nil, nil
	p.line, p.lineW = p.line[:0], 0
}

// run interprète tout le flux puis renvoie l'avertissement éventuel.
func (p *parser) run(ctx context.Context, out render.Emitter) error {
	p.ctx = ctx
	checked := -ctxEvery
	for p.i < len(p.data) {
		// ctx est consulté tous les ctxEvery octets consommés, et après toute
		// impression qui l'a trouvé annulé (halted).
		if p.halted || p.i-checked >= ctxEvery {
			if err := ctx.Err(); err != nil {
				return err
			}
			checked = p.i
		}
		if err := p.step(out); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(p.line) > 0 {
		p.printLine(p.spacing) // ligne en attente sans LF final
	}
	if err := p.emit(out); err != nil {
		return err
	}
	if p.pages == 0 {
		return errors.New("ESC/POS : aucun contenu imprimable")
	}
	var parts []string
	if !p.ignored.Empty() {
		parts = append(parts, "séquences ignorées : "+p.ignored.Join())
	}
	if !p.truncSeq.Empty() {
		parts = append(parts, "séquences tronquées : "+p.truncSeq.Join())
	}
	if !p.unrendered.Empty() {
		parts = append(parts, "non rendu : "+p.unrendered.Join())
	}
	if p.tapeTruncated {
		parts = append(parts, truncatedMsg)
	}
	return render.NewWarning(p.ignored.Overflow() || p.truncSeq.Overflow() || p.unrendered.Overflow(), parts...)
}

// take consomme n octets ; ok = false (et tout le reste consommé) si le flux
// est plus court.
func (p *parser) take(n int) ([]byte, bool) {
	if n > len(p.data)-p.i {
		b := p.data[p.i:]
		p.i = len(p.data)
		return b, false
	}
	b := p.data[p.i : p.i+n]
	p.i += n
	return b, true
}

// args consomme n octets de paramètres de la séquence name ; une séquence
// coupée par la fin du flux est notée.
func (p *parser) args(name string, n int) ([]byte, bool) {
	b, ok := p.take(n)
	if !ok {
		p.truncSeq.Add(name)
	}
	return b, ok
}

// le16 lit un entier de deux octets (poids faible en tête).
func le16(b []byte) int { return int(b[0]) | int(b[1])<<8 }

// cmdName nomme une séquence pour l'avertissement.
func cmdName(prefix string, c byte) string {
	if c > 0x20 && c < 0x7f {
		return prefix + " " + string(rune(c))
	}
	return fmt.Sprintf("%s 0x%02X", prefix, c)
}

func (p *parser) step(out render.Emitter) error {
	b := p.data[p.i]
	p.i++
	switch b {
	case lf:
		p.printLine(p.spacing)
	case cr, nul:
	case ht:
		tab := 8 * fonts[0].w
		if w := (p.lineW/tab+1)*tab - p.lineW; p.lineW+w <= p.tape.width {
			p.add(blankItem(w))
		}
	case esc:
		p.escape()
	case gs:
		return p.group(out)
	case fs:
		p.fileSep()
	case dle:
		p.dataLink()
	default:
		if b < 0x20 {
			p.ignored.Add(fmt.Sprintf("0x%02X", b))
			return nil
		}
		if p.tape.full {
			return nil // ticket au plafond : le texte n'est plus mis en page
		}
		r := p.cp.DecodeByte(b)
		if p.onRune != nil {
			p.onRune(r)
		}
		p.add(charItem(r, p.st))
	}
	return nil
}

// escParams : nombre d'octets de paramètres des séquences ESC reconnues mais
// sans rendu (ignorées et listées).
var escParams = map[byte]int{
	' ': 1, '$': 2, '%': 1, '=': 1, '?': 1, 'B': 2, 'G': 1, 'K': 1, 'L': 0,
	'R': 1, 'S': 0, 'T': 1, 'U': 1, 'V': 1, 'W': 8, '\\': 2, 'c': 2, 'e': 1,
	'i': 0, 'm': 0, 'r': 1, 'u': 1, 'v': 0, '{': 1, '<': 0,
}

func (p *parser) escape() {
	if p.i >= len(p.data) {
		p.truncSeq.Add("ESC")
		return
	}
	c := p.data[p.i]
	p.i++
	name := cmdName("ESC", c)
	switch c {
	case '@':
		p.reset()
	case '!':
		if a, ok := p.args(name, 1); ok {
			n := a[0]
			p.st.fontB = n&0x01 != 0
			p.st.bold = n&0x08 != 0
			p.st.magY = 1 + int(n>>4&1)
			p.st.magX = 1 + int(n>>5&1)
			p.st.underline = int(n >> 7)
		}
	case 'E':
		if a, ok := p.args(name, 1); ok {
			p.st.bold = a[0]&1 != 0
		}
	case '-':
		if a, ok := p.args(name, 1); ok {
			p.st.underline = int(a[0] & 3 % 3)
		}
	case 'M':
		if a, ok := p.args(name, 1); ok {
			p.st.fontB = a[0]&1 != 0
		}
	case 'a':
		if a, ok := p.args(name, 1); ok {
			p.align = int(a[0] & 3 % 3)
		}
	case 't':
		if a, ok := p.args(name, 1); ok {
			if cp, known := codePages[int(a[0])]; known {
				p.cp = cp
			} else {
				p.unrendered.Add("ESC t " + strconv.Itoa(int(a[0])))
			}
		}
	case '2':
		p.spacing = defaultSpacing
	case '3':
		if a, ok := p.args(name, 1); ok {
			p.spacing = int(a[0])
		}
	case 'd':
		if a, ok := p.args(name, 1); ok {
			p.feed(int(a[0]) * p.spacing)
		}
	case 'J':
		if a, ok := p.args(name, 1); ok {
			p.feed(int(a[0]))
		}
	case 'p':
		p.args(name, 3) // tiroir-caisse : sans effet visuel
	case '*':
		p.columnImage()
	case '(':
		p.skipBlock("ESC ( ", 0)
	case 'D':
		// Taquets de tabulation : liste terminée par NUL (32 au plus).
		p.ignored.Add(name)
		for k := 0; k <= 32 && p.i < len(p.data); k++ {
			p.i++
			if p.data[p.i-1] == nul {
				break
			}
		}
	case '&':
		p.ignored.Add(name)
		p.userChars()
	default:
		p.ignored.Add(name)
		if n, ok := escParams[c]; ok {
			p.args(name, n)
		}
	}
}

// gsParams : comme escParams, pour les séquences GS.
var gsParams = map[byte]int{
	'$': 2, '/': 1, ':': 0, 'E': 1, 'I': 1, 'L': 2, 'P': 2, 'T': 1, 'W': 2,
	'\\': 2, '^': 3, 'b': 1, 'c': 0, 'f': 1, 'j': 1,
}

func (p *parser) group(out render.Emitter) error {
	if p.i >= len(p.data) {
		p.truncSeq.Add("GS")
		return nil
	}
	c := p.data[p.i]
	p.i++
	name := cmdName("GS", c)
	switch c {
	case '!':
		if a, ok := p.args(name, 1); ok {
			p.st.magX = min(int(a[0]>>4&7)+1, maxMag)
			p.st.magY = min(int(a[0]&7)+1, maxMag)
		}
	case 'B':
		if a, ok := p.args(name, 1); ok {
			p.st.reverse = a[0]&1 != 0
		}
	case 'h':
		if a, ok := p.args(name, 1); ok {
			p.barHeight = max(int(a[0]), 1)
		}
	case 'w':
		if a, ok := p.args(name, 1); ok {
			p.barModule = min(max(int(a[0]), 1), 6)
		}
	case 'H':
		if a, ok := p.args(name, 1); ok {
			p.hri = int(a[0] & 3)
		}
	case 'a', 'r':
		p.args(name, 1) // état automatique, état de l'imprimante : sans effet visuel
	case 'V':
		return p.cutPaper(out)
	case 'v':
		p.rasterImage()
	case 'k':
		p.barcode()
	case '(':
		p.skipBlock("GS ( ", 'k')
	case '8':
		// GS 8 L : longueur sur quatre octets.
		a, ok := p.args("GS 8", 5)
		if !ok {
			return nil
		}
		p.ignored.Add("GS 8 " + string(rune(min(a[0], '~'))))
		n := int(a[1]) | int(a[2])<<8 | int(a[3])<<16 | int(a[4])<<24
		p.args("GS 8 L", n)
	case '*':
		// Image téléchargée : x × y × 8 octets.
		p.ignored.Add(name)
		if a, ok := p.args(name, 2); ok {
			p.args(name, int(a[0])*int(a[1])*8)
		}
	default:
		p.ignored.Add(name)
		if n, ok := gsParams[c]; ok {
			p.args(name, n)
		}
	}
	return nil
}

// fsParams : séquences FS (caractères kanji, logos NV), toutes sans rendu.
var fsParams = map[byte]int{
	'!': 1, '&': 0, '-': 1, '.': 0, 'C': 1, 'S': 2, 'W': 1, 'p': 2,
}

func (p *parser) fileSep() {
	if p.i >= len(p.data) {
		p.truncSeq.Add("FS")
		return
	}
	c := p.data[p.i]
	p.i++
	name := cmdName("FS", c)
	if c == '(' {
		p.skipBlock("FS ( ", 0)
		return
	}
	p.ignored.Add(name)
	if n, ok := fsParams[c]; ok {
		p.args(name, n)
	}
}

// dataLink : requêtes temps réel DLE EOT/ENQ/DC4.
func (p *parser) dataLink() {
	if p.i >= len(p.data) {
		p.truncSeq.Add("DLE")
		return
	}
	switch c := p.data[p.i]; c {
	case 0x04:
		p.i++
		p.args("DLE EOT", 1) // état : sans effet visuel
	case 0x05:
		p.i++
		p.ignored.Add("DLE ENQ")
		p.args("DLE ENQ", 1)
	case 0x14:
		p.i++
		p.ignored.Add("DLE DC4")
		p.args("DLE DC4", 3)
	default:
		p.i++
		p.ignored.Add(cmdName("DLE", c))
	}
}

// skipBlock saute une séquence « X ( c pL pH données » ; le QR (GS ( k) est
// confié à qrCommand quand c vaut handled.
func (p *parser) skipBlock(prefix string, handled byte) {
	if p.i >= len(p.data) {
		p.truncSeq.Add(prefix[:len(prefix)-1])
		return
	}
	c := p.data[p.i]
	p.i++
	name := prefix + cmdName("", c)[1:]
	hdr, ok := p.args(name, 2)
	if !ok {
		return
	}
	payload, ok := p.args(name, le16(hdr))
	if !ok {
		return
	}
	if handled != 0 && c == handled {
		p.qrCommand(payload)
		return
	}
	p.ignored.Add(name)
}

// userChars saute ESC & y c1 c2 [x d1…d(y×x)]… (caractères définis).
func (p *parser) userChars() {
	a, ok := p.args("ESC &", 3)
	if !ok {
		return
	}
	y := int(a[0])
	for range max(int(a[2])-int(a[1])+1, 0) {
		x, ok := p.args("ESC &", 1)
		if !ok {
			return
		}
		if _, ok := p.args("ESC &", y*int(x[0])); !ok {
			return
		}
	}
}

// add ajoute un élément à la ligne en attente, en imprimant d'abord la ligne
// si l'élément ne tient plus dans la largeur.
func (p *parser) add(it item) {
	if p.tape.full {
		return
	}
	if p.lineW > 0 && p.lineW+it.w > p.tape.width {
		p.printLine(p.spacing)
	}
	p.line = append(p.line, it)
	p.lineW += it.w
}

// printLine imprime la ligne en attente (éléments alignés en bas de ligne) et
// avance du plus grand de minAdvance et de la hauteur de la ligne.
func (p *parser) printLine(minAdvance int) {
	if p.stopped() {
		p.line, p.lineW = p.line[:0], 0
		return
	}
	lineH := 0
	for _, it := range p.line {
		lineH = max(lineH, it.h)
	}
	if len(p.line) > 0 {
		p.tape.content = true
	}
	dst := p.advance(max(lineH, minAdvance))
	if dst != nil {
		x := p.alignX(p.lineW)
		for _, it := range p.line {
			it.draw(dst, x, dst.Rect.Min.Y+lineH-it.h)
			x += it.w
		}
	}
	p.line, p.lineW = p.line[:0], 0
}

// feed imprime la ligne en attente (s'il y en a une), puis avance de n points.
func (p *parser) feed(n int) {
	if len(p.line) > 0 {
		p.printLine(p.spacing)
	}
	if n > 0 && !p.stopped() {
		p.advance(n)
	}
}

// advance réserve h rangées du ticket et note le dépassement du plafond.
func (p *parser) advance(h int) *image.Gray {
	dst := p.tape.advance(h)
	if p.tape.full {
		p.tapeTruncated = true
	}
	return dst
}

// alignX renvoie l'abscisse d'un élément de largeur w selon l'alignement.
func (p *parser) alignX(w int) int {
	free := max(p.tape.width-w, 0)
	switch p.align {
	case 1:
		return free / 2
	case 2:
		return free
	}
	return 0
}

// block imprime un élément pleine ligne (image raster, code-barres) de
// largeur w et hauteur h : la ligne en attente est imprimée d'abord.
func (p *parser) block(w, h int, draw func(dst *image.Gray, x int)) {
	if len(p.line) > 0 {
		p.printLine(p.spacing)
	}
	if p.tape.full || h <= 0 || p.stopped() {
		return
	}
	p.tape.content = true
	if dst := p.advance(h); dst != nil {
		draw(dst, p.alignX(w))
	}
}

// emit émet le ticket en cours s'il contient quelque chose, puis en commence
// un nouveau.
func (p *parser) emit(out render.Emitter) error {
	if !p.tape.content {
		p.tape = tape{width: p.tape.width}
		return nil
	}
	img := p.tape.page()
	p.tape = tape{width: p.tape.width}
	if err := out.Image(img); err != nil {
		return err
	}
	p.pages++
	return nil
}

// cutPaper : GS V m [n]. Les formes 65/66 avancent de n points avant la coupe.
func (p *parser) cutPaper(out render.Emitter) error {
	a, ok := p.args("GS V", 1)
	if !ok {
		return nil
	}
	feed := 0
	switch m := a[0]; m {
	case 0, 1, '0', '1':
	case 65, 66, 97, 98, 103, 104:
		n, ok := p.args("GS V", 1)
		if !ok {
			return nil
		}
		if m < 100 {
			feed = int(n[0])
		}
	default:
		p.ignored.Add("GS V " + strconv.Itoa(int(m)))
	}
	p.printLine(0)
	if feed > 0 {
		p.advance(feed)
	}
	return p.emit(out)
}

// rasterImage : GS v 0 m xL xH yL yH d1…dk, k = x × y.
func (p *parser) rasterImage() {
	const name = "GS v 0"
	a, ok := p.args(name, 6)
	if !ok {
		return
	}
	if a[0] != '0' {
		p.ignored.Add(cmdName("GS v", a[0]))
		p.i -= 5 // seul l'octet suivant GS v est consommé
		return
	}
	m := int(a[1] & 3)
	sx, sy := 1+m&1, 1+m>>1
	x, y := le16(a[2:4]), le16(a[4:6])
	data, ok := p.args(name, x*y)
	if !ok && x > 0 {
		y = len(data) / x
	}
	if x == 0 || y == 0 {
		return
	}
	p.block(x*8*sx, y*sy, func(dst *image.Gray, left int) {
		drawRaster(dst, left, data, x, y, sx, sy)
	})
}

// columnImage : ESC * m nL nH d1…dk ; m = 0, 1 (8 points par colonne) ou 32,
// 33 (24 points). Les densités simples doublent la largeur, les modes 8
// points triplent la hauteur (60 dpi verticaux).
func (p *parser) columnImage() {
	const name = "ESC *"
	a, ok := p.args(name, 3)
	if !ok {
		return
	}
	m := a[0]
	bpc, sy := 1, 3
	if m&32 != 0 {
		bpc, sy = 3, 1
	}
	sx := 2 - int(m&1)
	cols := le16(a[1:3])
	data, ok := p.args(name, cols*bpc)
	if !ok {
		cols = len(data) / bpc
	}
	if cols == 0 || p.tape.full {
		return
	}
	if p.lineW > 0 && p.lineW+cols*sx > p.tape.width {
		p.printLine(p.spacing)
	}
	// Les colonnes au-delà de la largeur sont perdues, comme à l'impression.
	w := min(cols*sx, p.tape.width-p.lineW)
	p.add(columnItem(data, cols, bpc, sx, sy, w))
}

// symbologies : types GS k pris en charge (formes 0–6 et 65–73).
var symbologies = map[byte]render.Symbology{
	0:  render.UPCA,
	65: render.UPCA,
	2:  render.EAN13,
	67: render.EAN13,
	4:  render.Code39,
	69: render.Code39,
	73: render.Code128,
}

// barcode : GS k m d1…dk NUL (m ≤ 6) ou GS k m n d1…dn (m ≥ 65).
func (p *parser) barcode() {
	const name = "GS k"
	a, ok := p.args(name, 1)
	if !ok {
		return
	}
	m := a[0]
	var data []byte
	switch {
	case m <= 6:
		start := p.i
		for p.i < len(p.data) && p.data[p.i] != nul {
			p.i++
		}
		data = p.data[start:p.i]
		if p.i == len(p.data) {
			p.truncSeq.Add(name)
			return
		}
		p.i++ // NUL
	case m >= 65 && m <= 73:
		n, ok := p.args(name, 1)
		if !ok {
			return
		}
		if data, ok = p.args(name, int(n[0])); !ok {
			return
		}
	default:
		p.ignored.Add(name + " " + strconv.Itoa(int(m)))
		return
	}
	sym, ok := symbologies[m]
	if !ok {
		p.unrendered.Add(name + " " + strconv.Itoa(int(m)))
		return
	}
	if p.tape.full || p.stopped() {
		return // rien ne serait dessiné : pas d'encodage
	}
	text := string(data)
	switch sym {
	case render.Code128:
		text = code128Text(data)
	case render.Code39:
		text = trimStars(text)
	}
	bc := render.Encode1D(sym, text)
	if bc == nil {
		p.unrendered.Add(name + " (données invalides)")
		return
	}
	p.drawLinear(bc, text)
}

// code128Text décode les données CODE128 d'ESC/POS : « {A », « {B », « {C »
// choisissent le jeu (encodage refait par la bibliothèque), « {{ » vaut « { »,
// les autres « {x » (FNC) sont omis ; en jeu C, chaque octet vaut deux chiffres.
func code128Text(data []byte) string {
	var out []byte
	setC := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c == '{' && i+1 < len(data) {
			i++
			switch data[i] {
			case 'C':
				setC = true
			case 'A', 'B':
				setC = false
			case '{':
				out = append(out, '{')
			}
			continue
		}
		if setC {
			out = append(out, byte('0'+c/10%10), byte('0'+c%10))
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// trimStars retire les « * » de début et de fin d'un CODE39.
func trimStars(s string) string {
	for len(s) > 0 && s[0] == '*' {
		s = s[1:]
	}
	for len(s) > 0 && s[len(s)-1] == '*' {
		s = s[:len(s)-1]
	}
	return s
}

// drawLinear imprime un code-barres linéaire avec son texte HRI (police A,
// centré) au-dessus et/ou au-dessous selon GS H.
func (p *parser) drawLinear(bc barcode.Barcode, text string) {
	w := bc.Bounds().Dx() * p.barModule
	textH := fonts[0].h
	above, below := p.hri&1 != 0, p.hri&2 != 0
	h := p.barHeight
	top := 0
	if above {
		h += textH
		top = textH
	}
	if below {
		h += textH
	}
	module, barH := p.barModule, p.barHeight
	plain := style{magX: 1, magY: 1}
	p.block(w, h, func(dst *image.Gray, x int) {
		y := dst.Rect.Min.Y
		drawBarcode(dst, bc, x, y+top, module, barH)
		tx := x + (w-utf8.RuneCountInString(text)*fonts[0].w)/2
		for i, r := range []rune(text) {
			if above {
				drawChar(dst, tx+i*fonts[0].w, y, r, plain)
			}
			if below {
				drawChar(dst, tx+i*fonts[0].w, y+top+barH, r, plain)
			}
		}
	})
}

// qrLevels : niveaux de correction de GS ( k 49 69.
var qrLevels = map[byte]qr.ErrorCorrectionLevel{
	48: qr.L,
	49: qr.M,
	50: qr.Q,
	51: qr.H,
}

// symbols2D : nom des symboles 2D (cn de GS ( k) autres que le QR.
var symbols2D = map[byte]string{
	48: "PDF417",
	50: "MaxiCode",
	51: "GS1 DataBar",
	52: "composite",
	53: "Aztec",
	54: "DataMatrix",
}

// qrCommand : GS ( k pL pH cn fn [paramètres] ; seul cn = 49 (QR) est rendu.
func (p *parser) qrCommand(payload []byte) {
	if len(payload) < 2 {
		p.ignored.Add("GS ( k")
		return
	}
	cn, fn, params := payload[0], payload[1], payload[2:]
	if cn != 49 {
		name, ok := symbols2D[cn]
		if !ok {
			name = strconv.Itoa(int(cn))
		}
		p.unrendered.Add("GS ( k (" + name + ")")
		return
	}
	switch fn {
	case 65, 82: // modèle (QR standard rendu), lecture de la taille
	case 67:
		if len(params) > 0 {
			p.qrModule = min(max(int(params[0]), 1), maxQRModule)
		}
	case 69:
		if len(params) > 0 {
			if l, ok := qrLevels[params[0]]; ok && l != p.qrLevel {
				p.qrLevel, p.qrCode = l, nil
			}
		}
	case 80:
		p.qrData, p.qrCode = nil, nil
		if len(params) < 1 {
			return
		}
		if len(params)-1 > render.MaxQRData {
			p.unrendered.Add("GS ( k (QR de plus de 7089 octets)")
			return
		}
		p.qrData = params[1:]
	case 81:
		p.printQR()
	default:
		p.ignored.Add("GS ( k 49 " + strconv.Itoa(int(fn)))
	}
}

// printQR imprime le QR mémorisé.
func (p *parser) printQR() {
	if len(p.qrData) == 0 || p.tape.full || p.stopped() {
		return
	}
	if p.qrCode == nil {
		if p.qrCode = render.EncodeQR(string(p.qrData), p.qrLevel); p.qrCode == nil {
			p.unrendered.Add("GS ( k (QR non encodable)")
			p.qrData = nil // inutile de réessayer à chaque impression
			return
		}
	}
	bc := p.qrCode
	module := p.qrModule
	n := bc.Bounds().Dx() * module
	p.block(n, n, func(dst *image.Gray, x int) {
		drawBarcode(dst, bc, x, dst.Rect.Min.Y, module, module)
	})
}
