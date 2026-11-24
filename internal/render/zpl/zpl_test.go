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
	big := strings.Repeat("A", maxInput+1)
	_, err := run(t, big, prn(203))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trop volumineux")
}
