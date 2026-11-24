package render

import (
	"image"
	"image/color"
	"image/draw"
	"sync"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// Police partagée par les moteurs d'étiquettes et de tickets (EPL, ESC/POS) :
// Go Mono (licence BSD, chasse fixe, Latin-1 et « € » compris), rasterisée à
// la taille de chaque cellule. Une cellule non agrandie mesure
// GlyphWidth×GlyphHeight points ; agrandie de (scaleX, scaleY), elle mesure
// GlyphWidth*scaleX × GlyphHeight*scaleY points, et le glyphe y est ajusté.
const (
	// GlyphWidth et GlyphHeight sont les dimensions d'une cellule non agrandie.
	GlyphWidth  = 7
	GlyphHeight = 13
	// maxScale borne les facteurs d'agrandissement (entrée non fiable).
	maxScale = 64
	// maxCachedPixels borne la mémoire du cache de glyphes (cellules
	// cumulées) ; au-delà, le cache est vidé.
	maxCachedPixels = 8 << 20
	// inkThreshold : couverture (0–255) à partir de laquelle un point est noir.
	inkThreshold = 0x70
)

// glyphKey identifie un glyphe rasterisé dans une cellule.
type glyphKey struct {
	r      rune
	sx, sy int
}

// glyphMask est un glyphe binaire aux dimensions de sa cellule (w × h).
type glyphMask struct {
	w, h int
	bits []bool
}

var (
	monoFont = sync.OnceValue(func() *opentype.Font {
		f, err := opentype.Parse(gomono.TTF)
		if err != nil {
			panic("police Go Mono illisible : " + err.Error())
		}
		return f
	})

	// glyphMu protège les deux caches : les faces opentype ne sont pas sûres
	// en accès concurrent.
	glyphMu      sync.Mutex
	faces        = map[int]font.Face{} // par hauteur de cellule
	glyphs       = map[glyphKey]*glyphMask{}
	cachedPixels int
)

// TextWidth renvoie la largeur en points de s agrandie de scaleX : un
// caractère (rune) occupe GlyphWidth*scaleX points, quel que soit son glyphe.
// scaleX est ramené dans [1, 64].
func TextWidth(s string, scaleX int) int {
	return utf8.RuneCountInString(s) * GlyphWidth * clampScale(scaleX)
}

// Text dessine s en noir sur dst, dont (x, y) est le coin supérieur gauche de
// la première cellule (GlyphWidth*scaleX × GlyphHeight*scaleY points),
// scaleX et scaleY étant ramenés dans [1, 64]. Le glyphe est rasterisé à la
// taille de la cellule et n'en déborde pas ; bold l'élargit de
// max(1, scaleX/2) points vers la droite (la largeur de TextWidth ne change
// pas). Tout ce qui sort de dst.Bounds() est rogné ; les runes absentes de la
// police laissent leur cellule vide. Seul Set de dst est utilisé, et la
// couleur écrite est noire : un dst enveloppe peut la remplacer (texte blanc,
// rotation, réduction).
func Text(dst draw.Image, x, y int, s string, scaleX, scaleY int, bold bool) {
	scaleX, scaleY = clampScale(scaleX), clampScale(scaleY)
	bounds := dst.Bounds()
	step := GlyphWidth * scaleX
	boldDx := 0
	if bold {
		boldDx = max(1, scaleX/2)
	}
	for _, r := range s {
		cell := image.Rect(x, y, x+step+boldDx, y+GlyphHeight*scaleY)
		if cell.Overlaps(bounds) {
			if m := glyph(r, scaleX, scaleY); m != nil {
				drawMask(dst, bounds, m, x, y, boldDx)
			}
		}
		x += step
	}
}

// drawMask pose les points noirs de m en (x, y), chaque segment noir d'une
// rangée étant prolongé de boldDx points vers la droite.
func drawMask(dst draw.Image, bounds image.Rectangle, m *glyphMask, x, y, boldDx int) {
	for cy := range m.h {
		py := y + cy
		if py < bounds.Min.Y || py >= bounds.Max.Y {
			continue
		}
		row := m.bits[cy*m.w : (cy+1)*m.w]
		for cx := 0; cx < m.w; cx++ {
			if !row[cx] {
				continue
			}
			end := cx
			for end < m.w && row[end] {
				end++
			}
			for px := max(x+cx, bounds.Min.X); px < min(x+end+boldDx, bounds.Max.X); px++ {
				dst.Set(px, py, color.Black)
			}
			cx = end
		}
	}
}

// glyph renvoie le masque de r dans une cellule agrandie de (sx, sy), depuis
// le cache ou rasterisé à la demande ; nil si r est absente de la police.
func glyph(r rune, sx, sy int) *glyphMask {
	key := glyphKey{r: r, sx: sx, sy: sy}
	glyphMu.Lock()
	defer glyphMu.Unlock()
	if m, ok := glyphs[key]; ok {
		return m
	}
	m := rasterize(r, GlyphWidth*sx, GlyphHeight*sy)
	if m == nil {
		// Rune absente : pas mise en cache (une entrée hostile peut en
		// contenir un nombre illimité de distinctes), la recherche dans la
		// table cmap suffit à la rejeter la fois suivante.
		return nil
	}
	if cachedPixels+m.w*m.h > maxCachedPixels {
		glyphs, cachedPixels = map[glyphKey]*glyphMask{}, 0
	}
	cachedPixels += m.w * m.h
	glyphs[key] = m
	return m
}

// rasterize dessine r avec la face dont ascendante + descendante valent h,
// puis ajuste sa chasse (≈ 0,6 em) à la largeur w de la cellule au plus
// proche voisin. glyphMu doit être tenu.
func rasterize(r rune, w, h int) *glyphMask {
	f := monoFont()
	var buf sfnt.Buffer
	if idx, err := f.GlyphIndex(&buf, r); err != nil || idx == 0 {
		return nil
	}
	face := faces[h]
	if face == nil {
		var err error
		size := float64(h) * float64(f.UnitsPerEm()) / unitsHeight(f, &buf)
		face, err = opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		if err != nil {
			return nil
		}
		faces[h] = face
	}
	adv, ok := face.GlyphAdvance(r)
	if !ok {
		return nil
	}
	natW := max(adv.Ceil(), 1)
	nat := image.NewAlpha(image.Rect(0, 0, natW, h))
	dot := fixed.P(0, face.Metrics().Ascent.Round())
	dr, mask, maskp, _, ok := face.Glyph(dot, r)
	if !ok {
		return nil
	}
	draw.DrawMask(nat, dr, image.Opaque, image.Point{}, mask, maskp, draw.Over)
	m := &glyphMask{w: w, h: h, bits: make([]bool, w*h)}
	for cy := range h {
		for cx := range w {
			m.bits[cy*w+cx] = nat.AlphaAt(cx*natW/w, cy).A >= inkThreshold
		}
	}
	return m
}

// unitsHeight renvoie ascendante + descendante de f en unités de dessin.
func unitsHeight(f *opentype.Font, buf *sfnt.Buffer) float64 {
	em := fixed.I(int(f.UnitsPerEm()))
	m, err := f.Metrics(buf, em, font.HintingNone)
	if err != nil || m.Ascent+m.Descent <= 0 {
		return float64(f.UnitsPerEm())
	}
	return float64((m.Ascent + m.Descent).Round())
}

func clampScale(n int) int { return min(max(n, 1), maxScale) }
