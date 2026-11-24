package render_test

import (
	"image"
	"image/color"
	"image/draw"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/printpit/printpit/internal/render"
)

// blackBounds renvoie le rectangle englobant des pixels noirs de img.
func blackBounds(img *image.Gray) image.Rectangle {
	r := image.Rectangle{}
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			if img.GrayAt(x, y).Y == 0 {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}

func whiteGray(w, h int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	return img
}

func TestTextWidth(t *testing.T) {
	assert.Equal(t, 0, render.TextWidth("", 1))
	assert.Equal(t, 7, render.TextWidth("A", 1))
	assert.Equal(t, 5*7*3, render.TextWidth("HELLO", 3))
	assert.Equal(t, 3*7*2, render.TextWidth("é€a", 2), "largeur en caractères, pas en octets")
	assert.Equal(t, 7, render.TextWidth("A", 0), "échelle minimale 1")
}

func TestTextDrawsBlackPixelsWithinBox(t *testing.T) {
	img := whiteGray(200, 100)
	render.Text(img, 10, 20, "Hi", 2, 3, false)
	b := blackBounds(img)
	assert.False(t, b.Empty())
	assert.GreaterOrEqual(t, b.Min.X, 10)
	assert.GreaterOrEqual(t, b.Min.Y, 20)
	assert.LessOrEqual(t, b.Max.X, 10+render.TextWidth("Hi", 2))
	assert.LessOrEqual(t, b.Max.Y, 20+13*3)
}

func TestTextScaleGrowsGlyphs(t *testing.T) {
	small, big := whiteGray(200, 100), whiteGray(200, 100)
	render.Text(small, 0, 0, "H", 1, 1, false)
	render.Text(big, 0, 0, "H", 3, 3, false)
	bs, bb := blackBounds(small), blackBounds(big)
	// Glyphe rasterisé à chaque taille (pas de blocs) : ×3 au point près par
	// point d'origine.
	assert.InDelta(t, 3*bs.Dx(), bb.Dx(), 3)
	assert.InDelta(t, 3*bs.Dy(), bb.Dy(), 3)
}

// glyphPixels dessine s seul (échelle 2) et renvoie sa matrice noir/blanc.
func glyphPixels(s string) []uint8 {
	img := whiteGray(14, 26)
	render.Text(img, 0, 0, s, 2, 2, false)
	return img.Pix
}

func TestTextAccentsAndEuro(t *testing.T) {
	seen := map[string]string{}
	for _, s := range []string{"€", "é", "à", "e", "a"} {
		pix := glyphPixels(s)
		n := 0
		for _, p := range pix {
			if p == 0 {
				n++
			}
		}
		assert.Greater(t, n, 10, "%q dessiné", s)
		if other, dup := seen[string(pix)]; dup {
			t.Errorf("%q et %q ont le même rendu", s, other)
		}
		seen[string(pix)] = s
	}
}

func TestTextMissingRuneLeavesCellEmpty(t *testing.T) {
	img := whiteGray(20, 20)
	render.Text(img, 0, 0, "\U0010FFFD", 1, 1, false)
	assert.Equal(t, whiteGray(20, 20).Pix, img.Pix)
}

func TestTextBoldAddsPixels(t *testing.T) {
	plain, bold := whiteGray(50, 20), whiteGray(50, 20)
	render.Text(plain, 0, 0, "I", 1, 1, false)
	render.Text(bold, 0, 0, "I", 1, 1, true)
	count := func(img *image.Gray) (n int) {
		for _, p := range img.Pix {
			if p == 0 {
				n++
			}
		}
		return n
	}
	assert.Greater(t, count(bold), count(plain))
}

func TestTextClipsOutsideDestination(t *testing.T) {
	img := whiteGray(20, 20)
	assert.NotPanics(t, func() {
		render.Text(img, -1000, -1000, "clipped", 4, 4, true)
		render.Text(img, 1<<30, 1<<30, "clipped", 4, 4, false)
		render.Text(img, 5, 5, "é中", 0, -2, false)
	})
	assert.Equal(t, color.Gray{Y: 255}, img.GrayAt(19, 19))
}

func TestTextBoldWidensByHalfScale(t *testing.T) {
	plain, bold := whiteGray(100, 60), whiteGray(100, 60)
	render.Text(plain, 0, 0, "I", 4, 4, false)
	render.Text(bold, 0, 0, "I", 4, 4, true)
	assert.Equal(t, blackBounds(plain).Dx()+2, blackBounds(bold).Dx(), "max(1, 4/2) = 2 points")
}
