package escpos

import (
	"image"
	"image/color"

	"github.com/boombuler/barcode"

	"github.com/printpit/printpit/internal/render"
)

const (
	// maxTapeHeight plafonne la hauteur d'un ticket rendu (points).
	maxTapeHeight = 20000
	// maxTapeWidth borne la largeur de bande déduite du profil (points) : la
	// mémoire d'un ticket reste sous maxTapeWidth × maxTapeHeight octets.
	maxTapeWidth = 1024
	// maxMag borne l'agrandissement des caractères (GS !).
	maxMag = 8
)

// Polices ESC/POS : cellules de 12×24 (A) et 9×17 (B) points. Faute de police
// dédiée, la police bitmap partagée (7×13) est dessinée à l'échelle 2 (14×26)
// puis réduite au plus proche voisin dans la cellule : l'aspect est approché,
// mais l'encombrement (colonnes par ligne, hauteur de ligne) est exact.
var fonts = [2]struct{ w, h int }{
	{12, 24},
	{9, 17},
}

// style est l'état typographique courant.
type style struct {
	fontB      bool
	bold       bool
	underline  int // épaisseur en points : 0, 1 ou 2
	reverse    bool
	magX, magY int // agrandissement 1–8
}

// cell renvoie la taille d'une cellule de caractère dans ce style.
func (s style) cell() (w, h int) {
	f := fonts[0]
	if s.fontB {
		f = fonts[1]
	}
	return f.w * s.magX, f.h * s.magY
}

// tape est le ticket en cours : une bande blanche de largeur fixe dont la
// hauteur croît avec le contenu, jusqu'à maxTapeHeight.
type tape struct {
	width   int
	img     *image.Gray // capacité ; seules les y premières rangées servent
	y       int         // hauteur utilisée
	full    bool        // plafond atteint : le reste du ticket est ignoré
	content bool        // quelque chose a été imprimé (une avance seule ne compte pas)
}

// advance réserve h rangées sous le contenu et renvoie la zone où dessiner
// (rognée au plafond) ; nil si le plafond était déjà atteint.
func (t *tape) advance(h int) *image.Gray {
	if t.full {
		return nil
	}
	top := t.y
	end := top + max(h, 0)
	if end > maxTapeHeight {
		end = maxTapeHeight
		t.full = true
	}
	t.grow(end)
	t.y = end
	return t.img.SubImage(image.Rect(0, top, t.width, end)).(*image.Gray)
}

// grow porte la capacité à au moins n rangées (doublement, plafonné).
func (t *tape) grow(n int) {
	if t.img != nil && t.img.Rect.Dy() >= n {
		return
	}
	old := 0
	if t.img != nil {
		old = t.img.Rect.Dy()
	}
	capacity := min(max(n, 2*old, 256), maxTapeHeight)
	img := image.NewGray(image.Rect(0, 0, t.width, capacity))
	if t.img != nil {
		copy(img.Pix, t.img.Pix)
	}
	for i := old * img.Stride; i < len(img.Pix); i++ {
		img.Pix[i] = 0xff
	}
	t.img = img
}

// page renvoie le ticket imprimé (au moins une rangée).
func (t *tape) page() image.Image {
	t.grow(1)
	return t.img.SubImage(image.Rect(0, 0, t.width, max(t.y, 1)))
}

// item est un élément d'une ligne en attente : caractère ou image en colonnes,
// dessiné, aligné en bas de ligne, quand la ligne est imprimée.
type item struct {
	w, h int
	draw func(dst *image.Gray, x, y int)
}

// fill noircit (ink = 0) ou blanchit (ink = 255) r, rogné à dst, par
// balayage direct de Pix.
func fill(dst *image.Gray, r image.Rectangle, ink uint8) {
	r = r.Intersect(dst.Rect)
	if r.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		start := dst.PixOffset(r.Min.X, y)
		row := dst.Pix[start : start+r.Dx()]
		for i := range row {
			row[i] = ink
		}
	}
}

// scaled est une vue de dst où le point source (u, v) tombe en
// (x + u·nx/dx, y + v·ny/dy) : la police partagée y est réduite à la cellule.
// Toute couleur écrite est remplacée par ink.
type scaled struct {
	dst            *image.Gray
	x, y           int
	nx, dx, ny, dy int
	bounds         image.Rectangle
	ink            uint8
}

func (s *scaled) ColorModel() color.Model { return color.GrayModel }
func (s *scaled) Bounds() image.Rectangle { return s.bounds }
func (s *scaled) At(int, int) color.Color { return color.White }

func (s *scaled) Set(u, v int, _ color.Color) {
	px, py := s.x+u*s.nx/s.dx, s.y+v*s.ny/s.dy
	if image.Pt(px, py).In(s.dst.Rect) {
		s.dst.SetGray(px, py, color.Gray{Y: s.ink})
	}
}

// drawChar dessine r dans le style st, coin supérieur gauche de sa cellule
// en (x, y).
func drawChar(dst *image.Gray, x, y int, r rune, st style) {
	cw, ch := st.cell()
	f := fonts[0]
	if st.fontB {
		f = fonts[1]
	}
	ink := uint8(0)
	if st.reverse {
		fill(dst, image.Rect(x, y, x+cw, y+ch), 0)
		ink = 255
	}
	sx, sy := 2*st.magX, 2*st.magY
	view := &scaled{
		dst:    dst,
		x:      x,
		y:      y,
		nx:     f.w,
		dx:     2 * render.GlyphWidth,
		ny:     f.h,
		dy:     2 * render.GlyphHeight,
		bounds: image.Rect(0, 0, (render.GlyphWidth+1)*sx, render.GlyphHeight*sy),
		ink:    ink,
	}
	render.Text(view, 0, 0, string(r), sx, sy, st.bold)
	if st.underline > 0 && !st.reverse {
		fill(dst, image.Rect(x, y+ch-st.underline*st.magY, x+cw, y+ch), 0)
	}
}

// charItem prépare un caractère pour la ligne en attente.
func charItem(r rune, st style) item {
	w, h := st.cell()
	return item{
		w: w,
		h: h,
		draw: func(dst *image.Gray, x, y int) {
			drawChar(dst, x, y, r, st)
		},
	}
}

// blankItem est un espace de largeur w (tabulation).
func blankItem(w int) item {
	return item{w: w, draw: func(*image.Gray, int, int) {}}
}

// columnItem prépare une image ESC * : cols colonnes de bpc octets (bit de
// poids fort en haut), chaque point devenant un bloc sx×sy ; w borne la
// largeur dessinée.
func columnItem(data []byte, cols, bpc, sx, sy, w int) item {
	return item{
		w: w,
		h: 8 * bpc * sy,
		draw: func(dst *image.Gray, x, y int) {
			for c := range min(cols, (w+sx-1)/sx) {
				for j := range bpc {
					b := data[c*bpc+j]
					for bit := range 8 {
						if b&(0x80>>bit) != 0 {
							row := j*8 + bit
							fill(dst, image.Rect(x+c*sx, y+row*sy, x+(c+1)*sx, y+(row+1)*sy), 0)
						}
					}
				}
			}
		},
	}
}

// drawRaster dessine une image GS v 0 de bytesPerRow octets par rangée
// (bit de poids fort à gauche), chaque point devenant un bloc sx×sy, dont le
// coin supérieur gauche est (x, dst.Rect.Min.Y). Seule la partie visible est
// parcourue.
func drawRaster(dst *image.Gray, x int, data []byte, bytesPerRow, rows, sx, sy int) {
	y0 := dst.Rect.Min.Y
	visibleRows := min(rows, (dst.Rect.Dy()+sy-1)/sy)
	visibleBytes := min(bytesPerRow, max(dst.Rect.Max.X-x, 0)/(8*sx)+1)
	for r := range visibleRows {
		line := data[r*bytesPerRow : r*bytesPerRow+visibleBytes]
		for i, b := range line {
			if b == 0 {
				continue
			}
			for bit := range 8 {
				if b&(0x80>>bit) != 0 {
					px := x + (i*8+bit)*sx
					fill(dst, image.Rect(px, y0+r*sy, px+sx, y0+(r+1)*sy), 0)
				}
			}
		}
	}
}

// drawBarcode dessine les modules noirs d'un code-barres : une seule rangée
// étirée sur h points pour un code linéaire, module carré mw×mw pour un code
// 2D. (x, y) est le coin supérieur gauche.
func drawBarcode(dst *image.Gray, bc barcode.Barcode, x, y, mw, h int) {
	b := bc.Bounds()
	for u := b.Min.X; u < b.Max.X; u++ {
		if b.Dy() == 1 {
			if render.IsDark(bc.At(u, 0)) {
				fill(dst, image.Rect(x+u*mw, y, x+(u+1)*mw, y+h), 0)
			}
			continue
		}
		for v := b.Min.Y; v < b.Max.Y; v++ {
			if render.IsDark(bc.At(u, v)) {
				fill(dst, image.Rect(x+u*mw, y+v*mw, x+(u+1)*mw, y+(v+1)*mw), 0)
			}
		}
	}
}
