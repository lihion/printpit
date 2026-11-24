package zpl

import (
	"bytes"
	"context"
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

func (c *collector) Image(image.Image) error { return nil }

func (c *collector) PNG(r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	c.pages = append(c.pages, b)
	return nil
}

const label = "^XA^FO50,50^A0N,50,50^FDBonjour^FS^FO50,150^BCN,100,Y,N,N^FD123456^FS^XZ"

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

func dims(t *testing.T, b []byte) (int, int) {
	t.Helper()
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	require.NoError(t, err)
	return cfg.Width, cfg.Height
}

func TestZPLSingleLabel(t *testing.T) {
	c, err := run(t, label, prn(203))
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	w, h := dims(t, c.pages[0])
	assert.InDelta(t, 812, w, 2)
	assert.InDelta(t, 1218, h, 2)
}

func TestZPLMultipleLabels(t *testing.T) {
	c, err := run(t, label+"\n"+label+"\n"+label, prn(203))
	require.NoError(t, err)
	assert.Len(t, c.pages, 3)
}

func TestZPLProfileDensity(t *testing.T) {
	c, err := run(t, label, prn(300))
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	w, _ := dims(t, c.pages[0])
	assert.InDelta(t, 812*1.5, w, 4)
}

func TestZPLRollMedia(t *testing.T) {
	p := prn(203)
	p.Media = []printer.Media{{Name: "4x6", WidthMM: 101.6, HeightMM: 0}}
	c, err := run(t, label, p)
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	_, h := dims(t, c.pages[0])
	assert.Equal(t, 150*8, h)
}

func TestZPLGarbage(t *testing.T) {
	assert.NotPanics(t, func() {
		c, err := run(t, "\x00\xff^XA^FD^^^~~~garbage\x01\x02", prn(203))
		if err == nil {
			assert.Empty(t, c.pages)
		}
	})
}

func TestZPLTooLarge(t *testing.T) {
	big := strings.Repeat("A", render.MaxInput+1)
	_, err := run(t, big, prn(203))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trop volumineux")
}

// limitEmitter échoue avec ErrMaxPages à la page n.
type limitEmitter struct {
	collector
	max int
}

func (l *limitEmitter) PNG(r io.Reader) error {
	if len(l.pages)+1 >= l.max {
		return render.ErrMaxPages
	}
	return l.collector.PNG(r)
}

func TestZPLMaxPagesPropagates(t *testing.T) {
	e := &limitEmitter{max: 2}
	err := Renderer{}.Render(context.Background(), render.Input{
		Printer: prn(203),
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(label + label + label)), nil },
	}, e)
	assert.ErrorIs(t, err, render.ErrMaxPages)
	assert.Len(t, e.pages, 1)
}

type cancelEmitter struct {
	collector
	cancel context.CancelFunc
}

func (c *cancelEmitter) PNG(r io.Reader) error {
	c.cancel()
	return c.collector.PNG(r)
}

func TestZPLContextCanceledBetweenLabels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e := &cancelEmitter{cancel: cancel}
	err := Renderer{}.Render(ctx, render.Input{
		Printer: prn(203),
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(label + label + label)), nil },
	}, e)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Len(t, e.pages, 1)
}

func TestZPLCopiesDoNotMultiplyPages(t *testing.T) {
	c, err := run(t, "^XA^PQ5^FO50,50^A0N,50,50^FDX^FS^XZ", prn(203))
	require.NoError(t, err)
	assert.Len(t, c.pages, 1)
}

// ^PW réduit la zone imprimable : zebrash garde la largeur du média et centre
// le contenu, tout ce qui dépasse ^PW est donc blanc.
func TestZPLPrintWidthHonored(t *testing.T) {
	c, err := run(t, "^XA^PW400^FO0,0^GB800,50,50^FS^XZ", prn(203))
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	img, err := png.Decode(bytes.NewReader(c.pages[0]))
	require.NoError(t, err)
	w := img.Bounds().Dx()
	assertLum := func(x int, black bool) {
		r, g, b, _ := img.At(x, 20).RGBA()
		assert.Equal(t, black, r+g+b < 3*0x8000, "x=%d", x)
	}
	assertLum(w/2, true)
	assertLum(50, false)
	assertLum(w-50, false)
}

func TestZPLHostileInputBounded(t *testing.T) {
	c, err := run(t, strings.Repeat("^XA^XZ", 1<<20), prn(203))
	assert.Empty(t, c.pages)
	assert.Error(t, err)

	// ^LL est ignoré par zebrash : la hauteur reste celle du média.
	c, err = run(t, "^XA^PW32000^LL32000^FO0,0^GB100,100,3^FS^XZ", prn(203))
	require.NoError(t, err)
	w, h := dims(t, c.pages[0])
	assert.LessOrEqual(t, w*h, 16<<20)
}

func TestZPLOversizedMediaRejected(t *testing.T) {
	p := prn(203)
	p.Media = []printer.Media{{Name: "4x6", WidthMM: 5000, HeightMM: 5000}}
	_, err := run(t, label, p)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trop grande")
}

func TestZPLHostileLowercaseBounded(t *testing.T) {
	data := strings.Repeat("^xa^xz", 1<<19) // 3 Mio, aucune étiquette
	c, err := run(t, data, prn(203))
	assert.Error(t, err)
	assert.Empty(t, c.pages)
}

func TestZPLSplitChunkCaseInsensitive(t *testing.T) {
	data := []byte(strings.Repeat("^xa^xz", 1<<19))
	chunk, rest := splitChunk(data)
	assert.Less(t, len(chunk), 2*chunkSize)
	assert.Equal(t, len(data), len(chunk)+len(rest))
	assert.True(t, strings.HasSuffix(string(chunk), "^xz"))
}

// blackPixels compte les pixels noirs d'un PNG.
func blackPixels(t *testing.T, b []byte) int {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	require.NoError(t, err)
	n := 0
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r+g+bl < 3*0x8000 {
				n++
			}
		}
	}
	return n
}

func TestZPLLabelsAcrossChunkBoundary(t *testing.T) {
	pad := "^FX" + strings.Repeat("x", chunkSize+10) + "^FS"
	doc := "^XA^FO0,0^GB100,100,100^FS^XZ" + // petite
		"^XA" + pad + "^FO0,0^GB300,100,100^FS^XZ" + // grande, franchit la frontière
		"^XA^FO0,0^GB200,100,100^FS^XZ" // moyenne
	require.Greater(t, len(doc), chunkSize)
	c, err := run(t, doc, prn(203))
	require.NoError(t, err)
	require.Len(t, c.pages, 3)
	a, b, d := blackPixels(t, c.pages[0]), blackPixels(t, c.pages[1]), blackPixels(t, c.pages[2])
	assert.Less(t, a, d)
	assert.Less(t, d, b)
}
