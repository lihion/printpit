package epl

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/render"
)

// collector recueille les PNG émis par le moteur.
type collector struct{ pages [][]byte }

func (c *collector) Image(img image.Image) error {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	c.pages = append(c.pages, buf.Bytes())
	return nil
}

func (c *collector) PNG(r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	c.pages = append(c.pages, b)
	return nil
}

func prn(dpi int) printer.Printer {
	return printer.Printer{
		DefaultMedia: "4x6",
		Media:        []printer.Media{{Name: "4x6", WidthMM: 101.6, HeightMM: 152.4}},
		Resolutions:  []int{dpi},
	}
}

func run(t *testing.T, data string, p printer.Printer) (*collector, error) {
	t.Helper()
	c := &collector{}
	err := Renderer{}.Render(context.Background(), render.Input{
		Printer: p,
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil },
		DPI:     150,
	}, c)
	return c, err
}

func decode(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	require.NoError(t, err)
	return img
}

func isBlack(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	return r == 0 && g == 0 && b == 0
}

// blackIn compte les pixels noirs dans r.
func blackIn(img image.Image, r image.Rectangle) (n int) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if isBlack(img, x, y) {
				n++
			}
		}
	}
	return n
}

// blackBox renvoie le rectangle englobant des pixels noirs.
func blackBox(img image.Image) image.Rectangle {
	var r image.Rectangle
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if isBlack(img, x, y) {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}

func TestEPLTextAndBarcode(t *testing.T) {
	c, err := run(t, "N\nq400\nQ300,24\nA20,20,0,2,1,1,N,\"HELLO\"\nB20,100,0,1,2,4,60,N,\"12345\"\nP1\n", prn(203))
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	img := decode(t, c.pages[0])
	assert.Equal(t, image.Rect(0, 0, 400, 300), img.Bounds())

	textBox := image.Rect(20, 20, 20+render.TextWidth("HELLO", 2), 20+13*2)
	assert.Greater(t, blackIn(img, textBox), 20, "texte")
	assert.Greater(t, blackIn(img, image.Rect(20, 100, 200, 160)), 200, "code-barres")
	// Ailleurs : blanc.
	assert.Zero(t, blackIn(img, image.Rect(0, 170, 400, 300)))
	assert.Zero(t, blackIn(img, image.Rect(300, 0, 400, 170)))
	assert.Zero(t, blackIn(img, image.Rect(0, 0, 20, 300)))
	assert.Zero(t, blackIn(img, image.Rect(20, 60, 400, 100)))
}

func TestEPLTwoPrintCommands(t *testing.T) {
	c, err := run(t, "N\nq200\nQ100,24\nA5,5,0,1,1,1,N,\"A\"\nP3\nN\nA5,5,0,1,1,1,N,\"B\"\nP1\n", prn(203))
	require.NoError(t, err)
	assert.Len(t, c.pages, 2, "une page par P, copies non multipliées")
}

func TestEPLRotation(t *testing.T) {
	boxes := make([]image.Rectangle, 4)
	for rot := range 4 {
		c, err := run(t, "N\nq400\nQ400,24\nA100,50,"+string(rune('0'+rot))+",2,1,1,N,\"HELLO\"\nP1\n", prn(203))
		require.NoError(t, err)
		boxes[rot] = blackBox(decode(t, c.pages[0]))
		assert.GreaterOrEqual(t, boxes[rot].Min.X, 100, "rot %d", rot)
		assert.GreaterOrEqual(t, boxes[rot].Min.Y, 50, "rot %d", rot)
	}
	assert.Greater(t, boxes[0].Dx(), boxes[0].Dy())
	assert.Greater(t, boxes[1].Dy(), boxes[1].Dx(), "rotation 90 : texte vertical")
	assert.Equal(t, boxes[0].Size(), boxes[2].Size())
	assert.Equal(t, boxes[1].Size(), boxes[3].Size())
	assert.Equal(t, boxes[0].Size(), image.Point{X: boxes[1].Dy(), Y: boxes[1].Dx()})
}

func TestEPLUnknownCommandListed(t *testing.T) {
	c, err := run(t, "N\nGG10,10,\"x\"\nA5,5,0,1,1,1,N,\"A\"\nZB\nGG1,2\nP1\n", prn(203))
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "commandes ignorées : GG, ZB", w.Msg)
	assert.Len(t, c.pages, 1, "le rendu continue malgré les commandes inconnues")
}

func TestEPLDefaultSizeFromProfile(t *testing.T) {
	for dpi, want := range map[int]image.Rectangle{
		203: image.Rect(0, 0, 812, 1218),
		300: image.Rect(0, 0, 1200, 1800),
	} {
		c, err := run(t, "N\nA5,5,0,1,1,1,N,\"A\"\nP1\n", prn(dpi))
		require.NoError(t, err)
		assert.Equal(t, want, decode(t, c.pages[0]).Bounds(), "dpi %d", dpi)
	}
}

func TestEPLMalformed(t *testing.T) {
	doc := "N\nA10,10\nB1,2\nb\nLO5\nX1,2\nq\nQ\nAx,y,0,1,1,1,N,\"A\"\nA1,1,0,1,1,1,N,unquoted\nA\"\nP1\n"
	assert.NotPanics(t, func() {
		c, err := run(t, doc, prn(203))
		var w *render.Warning
		require.ErrorAs(t, err, &w)
		assert.Contains(t, w.Msg, "commandes ignorées")
		assert.Len(t, c.pages, 1)
	})
}

func TestEPLSizeLimits(t *testing.T) {
	_, err := run(t, "N\nq40000\nQ100,24\nP1\n", prn(203))
	require.Error(t, err)
	var w *render.Warning
	assert.False(t, errors.As(err, &w))
	assert.Contains(t, err.Error(), "trop grande")

	_, err = run(t, "N\nq10000\nQ10000,24\nP1\n", prn(203))
	assert.ErrorContains(t, err, "trop grande")

	_, err = run(t, "N\nA1,1,0,1,1,1,N,\"A\"\nP1\n"+strings.Repeat("N\n", 9<<20), prn(203))
	assert.ErrorContains(t, err, "trop volumineux")
}

func TestEPLNoPrint(t *testing.T) {
	_, err := run(t, "N\nA1,1,0,1,1,1,N,\"A\"\n", prn(203))
	assert.ErrorContains(t, err, "aucune étiquette")
}

func TestEPLOffLabelClipped(t *testing.T) {
	doc := "N\nq100\nQ100,24\nA-5000,-5000,0,5,24,24,N,\"X\"\nA99999999,5,1,2,1,1,N,\"X\"\n" +
		"B-100,-100,3,1,20,20,500,B,\"123\"\nLO99999999999,0,5,5\nX-10,-10,3,200,200\nb50,50,Q,s40,eH,\"hello\"\nP1\n"
	c, err := run(t, doc, prn(203))
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	assert.Equal(t, image.Rect(0, 0, 100, 100), decode(t, c.pages[0]).Bounds())
}

func TestEPLGraphics(t *testing.T) {
	c, err := run(t, "N\nq200\nQ200,24\nLO10,10,100,20\nLW40,10,10,20\nX10,60,3,110,120\nP1\n", prn(203))
	require.NoError(t, err)
	img := decode(t, c.pages[0])
	assert.True(t, isBlack(img, 15, 15))
	assert.False(t, isBlack(img, 45, 15), "ligne blanche")
	assert.True(t, isBlack(img, 60, 15))
	assert.False(t, isBlack(img, 5, 15))
	assert.True(t, isBlack(img, 10, 60), "cadre : coin")
	assert.True(t, isBlack(img, 12, 100), "cadre : bord gauche, épaisseur 3")
	assert.False(t, isBlack(img, 60, 90), "intérieur du cadre vide")
}

func TestEPLInverseText(t *testing.T) {
	c, err := run(t, "N\nq200\nQ100,24\nA10,10,0,2,1,1,R,\"HI\"\nP1\n", prn(203))
	require.NoError(t, err)
	img := decode(t, c.pages[0])
	box := image.Rect(10, 10, 10+render.TextWidth("HI", 2), 10+26)
	black := blackIn(img, box)
	assert.Greater(t, black, box.Dx()*box.Dy()/2, "fond noir")
	assert.Less(t, black, box.Dx()*box.Dy(), "texte blanc")
}

func TestEPLBarcodeTypes(t *testing.T) {
	for name, cmd := range map[string]string{
		"code128":  `B10,10,0,1A,2,4,60,B,"ABC123"`,
		"code39":   `B10,10,0,3,2,4,60,N,"ABC123"`,
		"ean13":    `B10,10,0,E30,2,4,60,N,"123456789012"`,
		"upca":     `B10,10,0,UA0,2,4,60,N,"12345678901"`,
		"qr":       `b10,10,Q,s4,eM,"https://example.org"`,
		"inconnu":  `B10,10,0,P,2,4,60,N,"DATA"`,
		"invalide": `B10,10,0,E30,2,4,60,N,"pas des chiffres"`,
	} {
		t.Run(name, func(t *testing.T) {
			c, err := run(t, "N\nq400\nQ300,24\n"+cmd+"\nP1\n", prn(203))
			require.NoError(t, err)
			img := decode(t, c.pages[0])
			assert.Greater(t, blackIn(img, image.Rect(10, 10, 390, 290)), 100)
			assert.Zero(t, blackIn(img, image.Rect(0, 0, 10, 300)))
		})
	}
}

func TestEPLBarcodeRotated(t *testing.T) {
	c, err := run(t, "N\nq400\nQ400,24\nB100,50,1,1,2,4,60,N,\"ABC123\"\nP1\n", prn(203))
	require.NoError(t, err)
	box := blackBox(decode(t, c.pages[0]))
	assert.Greater(t, box.Dy(), box.Dx(), "code-barres couché")
	assert.GreaterOrEqual(t, box.Min.X, 100)
	assert.GreaterOrEqual(t, box.Min.Y, 50)
}

func TestEPLContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Renderer{}.Render(ctx, render.Input{
		Printer: prn(203),
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("N\nA1,1,0,1,1,1,N,\"A\"\nP1\n")), nil
		},
	}, &collector{})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestEPLMaxPagesPropagated(t *testing.T) {
	out := limitEmitter{}
	err := Renderer{}.Render(context.Background(), render.Input{
		Printer: prn(203),
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("N\nP1\nN\nP1\nN\nP1\n")), nil },
	}, &out)
	assert.ErrorIs(t, err, render.ErrMaxPages)
	assert.Equal(t, 2, out.n)
}

// limitEmitter refuse la troisième page, comme la file au plafond.
type limitEmitter struct{ n int }

func (l *limitEmitter) Image(image.Image) error {
	if l.n >= 2 {
		return render.ErrMaxPages
	}
	l.n++
	return nil
}
func (l *limitEmitter) PNG(io.Reader) error { return nil }
