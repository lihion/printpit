package epl

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"strconv"
	"strings"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/code128"
	"github.com/boombuler/barcode/code39"
	"github.com/boombuler/barcode/ean"
	"github.com/boombuler/barcode/qr"

	"github.com/printpit/printpit/internal/render"
)

// op est un élément du tampon d'image, dessiné à l'impression.
type op func(c *canvas)

// canvas est l'étiquette en cours de dessin.
type canvas struct {
	img *image.Gray
}

// draw dessine le tampon sur une étiquette blanche ; ctx est consulté entre
// deux éléments (le rendu abandonné s'arrête, l'appelant revérifie ctx).
func (l *label) draw(ctx context.Context) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, l.width, l.height))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	c := &canvas{img: img}
	for _, o := range l.ops {
		if ctx.Err() != nil {
			break
		}
		o(c)
	}
	return img
}

// xform est une vue de l'étiquette dans un repère local (u, v), dont le
// rectangle w×h est tourné de rot quarts de tour horaires puis posé de sorte
// que son encombrement ait (x, y) pour coin supérieur gauche. Elle implémente
// draw.Image : toute couleur écrite est remplacée par ink.
type xform struct {
	img        *image.Gray
	x, y, w, h int
	rot        int
	ink        uint8
}

func (c *canvas) view(x, y, w, h, rot int, ink uint8) *xform {
	return &xform{img: c.img, x: x, y: y, w: w, h: h, rot: rot & 3, ink: ink}
}

// forward envoie le point local (u, v) vers l'étiquette.
func (t *xform) forward(u, v int) (int, int) {
	switch t.rot {
	case 1:
		return t.x + t.h - 1 - v, t.y + u
	case 2:
		return t.x + t.w - 1 - u, t.y + t.h - 1 - v
	case 3:
		return t.x + v, t.y + t.w - 1 - u
	}
	return t.x + u, t.y + v
}

// inverse envoie un point de l'étiquette vers le repère local.
func (t *xform) inverse(px, py int) (int, int) {
	switch t.rot {
	case 1:
		return py - t.y, t.x + t.h - 1 - px
	case 2:
		return t.x + t.w - 1 - px, t.y + t.h - 1 - py
	case 3:
		return t.y + t.w - 1 - py, px - t.x
	}
	return px - t.x, py - t.y
}

func (t *xform) ColorModel() color.Model { return color.GrayModel }

// Bounds : rectangle local qui contient tout ce qui tombe sur l'étiquette.
func (t *xform) Bounds() image.Rectangle {
	b := t.img.Bounds()
	u0, v0 := t.inverse(b.Min.X, b.Min.Y)
	u1, v1 := t.inverse(b.Max.X-1, b.Max.Y-1)
	return image.Rect(min(u0, u1), min(v0, v1), max(u0, u1)+1, max(v0, v1)+1)
}

func (t *xform) At(u, v int) color.Color {
	px, py := t.forward(u, v)
	return t.img.GrayAt(px, py)
}

func (t *xform) Set(u, v int, _ color.Color) {
	px, py := t.forward(u, v)
	if image.Pt(px, py).In(t.img.Rect) {
		t.img.SetGray(px, py, color.Gray{Y: t.ink})
	}
}

// fill remplit le rectangle local [u0,u1)×[v0,v1) (rogné à l'étiquette).
func (t *xform) fill(u0, v0, u1, v1 int) {
	if u1 <= u0 || v1 <= v0 {
		return
	}
	ax, ay := t.forward(u0, v0)
	bx, by := t.forward(u1-1, v1-1)
	r := image.Rect(min(ax, bx), min(ay, by), max(ax, bx)+1, max(ay, by)+1).Intersect(t.img.Rect)
	if r.Empty() {
		return
	}
	draw.Draw(t.img, r, &image.Uniform{C: color.Gray{Y: t.ink}}, image.Point{}, draw.Src)
}

// buildOp traduit une commande de dessin. known = false pour une commande
// inconnue ; valid = false si un champ manque ou est incorrect.
func buildOp(cmd command) (o op, known, valid bool, note string) {
	switch cmd.name {
	case "A":
		o, valid, note = textOp(cmd)
		return o, true, valid, note
	case "B":
		o, valid = barcodeOp(cmd)
		return o, true, valid, ""
	case "b":
		o, valid = qrOp(cmd)
		return o, true, valid, ""
	case "LO", "LW":
		v, ok := ints(cmd, 4)
		if !ok {
			return nil, true, false, ""
		}
		ink := uint8(0)
		if cmd.name == "LW" {
			ink = 255
		}
		return func(c *canvas) { c.view(0, 0, 0, 0, 0, ink).fill(v[0], v[1], v[0]+v[2], v[1]+v[3]) }, true, true, ""
	case "X":
		v, ok := ints(cmd, 5)
		if !ok {
			return nil, true, false, ""
		}
		x1, y1, ep, x2, y2 := v[0], v[1], max(v[2], 1), v[3], v[4]
		return func(c *canvas) {
			t := c.view(0, 0, 0, 0, 0, 0)
			t.fill(x1, y1, x2, y1+ep)
			t.fill(x1, y2-ep+1, x2, y2+1)
			t.fill(x1, y1, x1+ep, y2)
			t.fill(x2-ep+1, y1, x2+1, y2)
		}, true, true, ""
	}
	return nil, false, false, ""
}

// fontScales : facteur d'agrandissement de la police bitmap par police EPL 1–5.
var fontScales = [...]int{1, 2, 3, 4, 5}

// clampMul borne un multiplicateur d'agrandissement.
func clampMul(n int) int { return min(max(n, 1), 24) }

// textOp : A x,y,rot,police,mh,mv,N|R,"texte".
// Une police hors 1–5 retombe sur la plus proche (1 ou 5), une rotation hors
// 0–3 sur 0 ; note décrit alors la correction (reprise dans le Warning).
func textOp(cmd command) (_ op, valid bool, note string) {
	v, ok := ints(cmd, 6)
	if !ok || len(cmd.args) < 8 || !cmd.args[7].quoted {
		return nil, false, ""
	}
	x, y, rot := v[0], v[1], v[2]
	var fixes []string
	if rot < 0 || rot > 3 {
		fixes = append(fixes, "rotation "+strconv.Itoa(rot)+" → 0")
		rot = 0
	}
	if font := min(max(v[3], 1), len(fontScales)); font != v[3] {
		fixes = append(fixes, "police "+strconv.Itoa(v[3])+" → "+strconv.Itoa(font))
		v[3] = font
	}
	if len(fixes) > 0 {
		note = "A (" + strings.Join(fixes, ", ") + ")"
	}
	scaleX := fontScales[v[3]-1] * clampMul(v[4])
	scaleY := fontScales[v[3]-1] * clampMul(v[5])
	inverse := strings.EqualFold(cmd.args[6].val, "R")
	s := cmd.args[7].val
	return func(c *canvas) {
		w, h := render.TextWidth(s, scaleX), render.GlyphHeight*min(scaleY, 64)
		if inverse {
			c.view(x, y, w, h, rot, 0).fill(0, 0, w, h)
			render.Text(c.view(x, y, w, h, rot, 255), 0, 0, s, scaleX, scaleY, false)
			return
		}
		render.Text(c.view(x, y, w, h, rot, 0), 0, 0, s, scaleX, scaleY, false)
	}, true, note
}

// encode1D encode les données d'un code-barres linéaire selon le type EPL ;
// nil si le type est inconnu ou les données invalides.
func encode1D(typ, data string) barcode.Barcode {
	if data == "" || len(data) > maxData {
		return nil
	}
	var bc barcode.Barcode
	var err error
	switch strings.ToUpper(typ) {
	case "1", "1A", "1B", "1C":
		bc, err = code128.Encode(data)
	case "3":
		bc, err = code39.Encode(data, false, true)
	case "E30":
		bc, err = ean.Encode(data)
	case "UA0":
		bc, err = ean.Encode("0" + data) // UPC-A = EAN-13 précédé d'un zéro
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	return bc
}

// barcodeOp : B x,y,rot,type,étroit,large,hauteur,B|N,"données".
func barcodeOp(cmd command) (op, bool) {
	v, ok := ints(cmd, 3)
	if !ok || len(cmd.args) < 9 || !cmd.args[8].quoted {
		return nil, false
	}
	narrow, ok1 := intArg(cmd, 4)
	height, ok2 := intArg(cmd, 6)
	if !ok1 || !ok2 || v[2] < 0 || v[2] > 3 {
		return nil, false
	}
	x, y, rot := v[0], v[1], v[2]
	typ, data := cmd.args[3].val, cmd.args[8].val
	narrow, height = min(max(narrow, 1), 20), min(max(height, 1), render.MaxLabelSide)
	readable := strings.EqualFold(cmd.args[7].val, "B")
	return func(c *canvas) {
		bc := encode1D(typ, data)
		if bc == nil {
			hatched(c, x, y, rot, min(narrow*(11*len(data)+35), 2000), min(height, 2000), typ)
			return
		}
		modules := bc.Bounds().Dx()
		w, h := modules*narrow, height
		textH := 0
		if readable {
			textH = render.GlyphHeight + 2
			w = max(w, render.TextWidth(data, 1))
			h += textH
		}
		t := c.view(x, y, w, h, rot, 0)
		drawModules(t, bc, 0, 0, narrow, height)
		if readable {
			render.Text(t, max((w-render.TextWidth(data, 1))/2, 0), height+2, data, 1, 1, false)
		}
	}, true
}

// drawModules dessine les modules noirs de la première ligne d'un code-barres
// (hauteur h) ou, pour un code 2D, de toutes ses lignes (module = h × h).
func drawModules(t *xform, bc barcode.Barcode, u0, v0, mw, h int) {
	b := bc.Bounds()
	for x := b.Min.X; x < b.Max.X; x++ {
		if b.Dy() == 1 {
			if isDark(bc.At(x, 0)) {
				t.fill(u0+x*mw, v0, u0+(x+1)*mw, v0+h)
			}
			continue
		}
		for y := b.Min.Y; y < b.Max.Y; y++ {
			if isDark(bc.At(x, y)) {
				t.fill(u0+x*mw, v0+y*mw, u0+(x+1)*mw, v0+(y+1)*mw)
			}
		}
	}
}

func isDark(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r+g+b < 3*0x8000
}

// qrOp : b x,y,Q,options…,"données" (options : sN module, eL|M|Q|H correction).
func qrOp(cmd command) (op, bool) {
	v, ok := ints(cmd, 2)
	if !ok || len(cmd.args) < 4 || !cmd.args[len(cmd.args)-1].quoted {
		return nil, false
	}
	x, y := v[0], v[1]
	typ := strings.ToUpper(cmd.args[2].val)
	data := cmd.args[len(cmd.args)-1].val
	module, level := 4, qr.M
	for _, a := range cmd.args[3 : len(cmd.args)-1] {
		if len(a.val) < 2 {
			continue
		}
		switch a.val[0] {
		case 's', 'S':
			if n, err := strconv.Atoi(a.val[1:]); err == nil {
				module = min(max(n, 1), 40)
			}
		case 'e', 'E':
			switch strings.ToUpper(a.val[1:]) {
			case "L":
				level = qr.L
			case "M":
				level = qr.M
			case "Q":
				level = qr.Q
			case "H":
				level = qr.H
			}
		}
	}
	return func(c *canvas) {
		var bc barcode.Barcode
		if typ == "Q" && data != "" && len(data) <= maxData {
			if b, err := qr.Encode(data, level, qr.Auto); err == nil {
				bc = b
			}
		}
		if bc == nil {
			hatched(c, x, y, 0, 100, 100, typ)
			return
		}
		n := bc.Bounds().Dx() * module
		drawModules(c.view(x, y, n, n, 0, 0), bc, 0, 0, module, module)
	}, true
}

// hatched dessine un cadre hachuré portant le nom du type, pour un code-barres
// non pris en charge ou invalide.
func hatched(c *canvas, x, y, rot, w, h int, typ string) {
	t := c.view(x, y, w, h, rot, 0)
	b := t.Bounds().Intersect(image.Rect(0, 0, w, h))
	for v := b.Min.Y; v < b.Max.Y; v++ {
		for u := b.Min.X; u < b.Max.X; u++ {
			if (u+v)%8 == 0 {
				t.Set(u, v, nil)
			}
		}
	}
	t.fill(0, 0, w, 1)
	t.fill(0, h-1, w, h)
	t.fill(0, 0, 1, h)
	t.fill(w-1, 0, w, h)
	// Nom du type sur fond blanc, au centre.
	tw := render.TextWidth(typ, 1)
	if tw+4 <= w && render.GlyphHeight+4 <= h {
		u, v := (w-tw)/2, (h-render.GlyphHeight)/2
		white := c.view(x, y, w, h, rot, 255)
		white.fill(u-2, v-2, u+tw+2, v+render.GlyphHeight+2)
		render.Text(c.view(x, y, w, h, rot, 0), u, v, typ, 1, 1, false)
	}
}
