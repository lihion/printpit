package render

import (
	"image"
	"image/draw"
	"unicode/utf8"

	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// Police bitmap partagée par les moteurs d'étiquettes et de tickets
// (EPL, ESC/POS) : basicfont.Face7x13 agrandie par facteurs entiers.
const (
	// GlyphWidth et GlyphHeight sont les dimensions d'une cellule non agrandie.
	GlyphWidth  = 7
	GlyphHeight = 13
	// maxScale borne les facteurs d'agrandissement (entrée non fiable).
	maxScale = 64
)

// TextWidth renvoie la largeur en points de s agrandie de scaleX : un
// caractère (rune) occupe GlyphWidth*scaleX points, quel que soit son glyphe.
// scaleX est ramené dans [1, 64].
func TextWidth(s string, scaleX int) int {
	return utf8.RuneCountInString(s) * GlyphWidth * clampScale(scaleX)
}

// Text dessine s en noir sur dst, dont (x, y) est le coin supérieur gauche de
// la première cellule (hauteur GlyphHeight*scaleY). Chaque point de la police
// devient un bloc scaleX×scaleY, scaleX et scaleY étant ramenés dans [1, 64] ;
// bold élargit chaque bloc de max(1, scaleX/2) points vers la droite (la
// largeur de TextWidth ne change pas). Tout ce qui sort de dst.Bounds() est rogné ;
// les runes sans glyphe laissent leur cellule vide. Seul Set de dst est
// utilisé, et la couleur écrite est noire : un dst enveloppe peut la
// remplacer (texte blanc, rotation).
func Text(dst draw.Image, x, y int, s string, scaleX, scaleY int, bold bool) {
	scaleX, scaleY = clampScale(scaleX), clampScale(scaleY)
	bounds := dst.Bounds()
	face := basicfont.Face7x13
	step := GlyphWidth * scaleX
	boldDx := 0
	if bold {
		boldDx = max(1, scaleX/2)
	}
	for _, r := range s {
		cell := image.Rect(x, y, x+step+boldDx, y+GlyphHeight*scaleY)
		if cell.Overlaps(bounds) {
			drawGlyph(dst, face, r, x, y, scaleX, scaleY, boldDx)
		}
		x += step
	}
}

func drawGlyph(dst draw.Image, face *basicfont.Face, r rune, x, y, scaleX, scaleY, boldDx int) {
	dr, mask, maskp, _, ok := face.Glyph(fixed.P(0, face.Ascent), r)
	if !ok {
		return
	}
	for py := dr.Min.Y; py < dr.Max.Y; py++ {
		for px := dr.Min.X; px < dr.Max.X; px++ {
			_, _, _, a := mask.At(maskp.X+px-dr.Min.X, maskp.Y+py-dr.Min.Y).RGBA()
			if a < 0x8000 {
				continue
			}
			block := image.Rect(x+px*scaleX, y+py*scaleY, x+(px+1)*scaleX+boldDx, y+(py+1)*scaleY)
			draw.Draw(dst, block, image.Black, image.Point{}, draw.Src)
		}
	}
}

func clampScale(n int) int { return min(max(n, 1), maxScale) }
