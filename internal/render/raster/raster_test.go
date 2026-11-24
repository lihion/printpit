package raster

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/render"
)

// Espaces colorimétriques PWG (valeurs cups_cspace_t) utilisés par les tests.
const (
	tW    = 0
	tRGB  = 1
	tK    = 3
	tCMYK = 6
	tSW   = 18
	tSRGB = 19
)

// testPage décrit une page à encoder ; fill remplit la ligne y (non compressée).
type testPage struct {
	width, height int
	xres, yres    int
	bpp, bpc      int
	colorSpace    int
	bytesPerLine  int // 0 : calculé depuis largeur et bpp
	fill          func(y int, line []byte)
}

func (p testPage) lineBytes() int {
	if p.bytesPerLine != 0 {
		return p.bytesPerLine
	}
	return (p.width*p.bpp + 7) / 8
}

// pwgHeader construit un en-tête de page PWG 5102.4 de 1796 octets.
func pwgHeader(p testPage) []byte {
	h := make([]byte, 1796)
	copy(h, "PwgRaster")
	put := func(off, v int) { binary.BigEndian.PutUint32(h[off:], uint32(v)) }
	put(276, p.xres)
	put(280, p.yres)
	put(372, p.width)
	put(376, p.height)
	put(384, p.bpc)
	put(388, p.bpp)
	put(392, p.lineBytes())
	put(400, p.colorSpace)
	return h
}

// urfHeader construit un en-tête de page URF de 32 octets.
func urfHeader(p testPage) []byte {
	h := make([]byte, 32)
	h[0] = byte(p.bpp)
	h[1] = byte(p.colorSpace)
	h[2] = 1 // recto seul
	h[3] = 4 // qualité normale
	binary.BigEndian.PutUint32(h[12:], uint32(p.width))
	binary.BigEndian.PutUint32(h[16:], uint32(p.height))
	binary.BigEndian.PutUint32(h[20:], uint32(p.xres))
	return h
}

// encodeLines écrit les lignes compressées (répétition de lignes, paquets de
// répétition et paquets littéraux) ; unit est la taille d'un « pixel » en octets.
func encodeLines(w io.Writer, p testPage, unit int) error {
	n := p.lineBytes()
	cur, prev := make([]byte, n), make([]byte, n)
	var out []byte
	y := 0
	for y < p.height {
		p.fill(y, cur)
		repeat := 0
		for y+repeat+1 < p.height && repeat < 255 {
			p.fill(y+repeat+1, prev)
			if !bytes.Equal(prev, cur) {
				break
			}
			repeat++
		}
		out = append(out[:0], byte(repeat))
		px := n / unit
		eq := func(a, b int) bool { return bytes.Equal(cur[a*unit:(a+1)*unit], cur[b*unit:(b+1)*unit]) }
		for i := 0; i < px; {
			run := 1
			for i+run < px && run < 128 && eq(i, i+run) {
				run++
			}
			if run >= 2 || i+1 == px {
				out = append(out, byte(run-1))
				out = append(out, cur[i*unit:(i+1)*unit]...)
				i += run
				continue
			}
			lit := 1
			for i+lit < px && lit < 128 && !(i+lit+1 < px && eq(i+lit, i+lit+1)) {
				lit++
			}
			if lit == 1 {
				out = append(out, 0)
			} else {
				out = append(out, byte(257-lit))
			}
			out = append(out, cur[i*unit:(i+lit)*unit]...)
			i += lit
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
		y += repeat + 1
	}
	return nil
}

func unitOf(p testPage) int {
	if p.bpp < 8 {
		return 1
	}
	return p.bpp / 8
}

// pwgStream encode des pages PWG complètes.
func pwgStream(t *testing.T, pages ...testPage) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("RaS2")
	for _, p := range pages {
		b.Write(pwgHeader(p))
		require.NoError(t, encodeLines(&b, p, unitOf(p)))
	}
	return b.Bytes()
}

// urfStream encode des pages URF ; count est le nombre de pages annoncé.
func urfStream(t *testing.T, count int, pages ...testPage) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("UNIRAST\x00")
	_ = binary.Write(&b, binary.BigEndian, uint32(count))
	for _, p := range pages {
		b.Write(urfHeader(p))
		require.NoError(t, encodeLines(&b, p, unitOf(p)))
	}
	return b.Bytes()
}

// pixels renvoie un remplisseur de lignes à partir d'un tableau de lignes.
func pixels(rows [][]byte) func(int, []byte) {
	return func(y int, line []byte) { copy(line, rows[y]) }
}

// collector est un Emitter de test qui garde les images.
type collector struct {
	pages []image.Image
	max   int // 0 : illimité
}

func (c *collector) Image(img image.Image) error {
	if c.max > 0 && len(c.pages) >= c.max {
		return render.ErrMaxPages
	}
	c.pages = append(c.pages, img)
	return nil
}

func (c *collector) PNG(io.Reader) error { panic("PNG inattendu") }

func inputOf(data []byte, dpi int) render.Input {
	return render.Input{
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		DPI:  dpi,
	}
}

func renderBytes(t *testing.T, rd render.Renderer, data []byte, dpi int) ([]image.Image, error) {
	t.Helper()
	c := &collector{}
	err := rd.Render(context.Background(), inputOf(data, dpi), c)
	return c.pages, err
}

// rgbAt renvoie la couleur 8 bits d'un pixel.
func rgbAt(img image.Image, x, y int) [3]uint8 {
	c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
	return [3]uint8{c.R, c.G, c.B}
}

func gray(v uint8) [3]uint8 { return [3]uint8{v, v, v} }

var (
	red   = [3]uint8{255, 0, 0}
	blue  = [3]uint8{0, 0, 255}
	white = gray(255)
	black = gray(0)
)

func TestPWGGray8(t *testing.T) {
	rows := [][]byte{
		{0, 0, 0, 10},
		{0, 0, 0, 10},
		{20, 30, 40, 50},
	}
	for _, cs := range []int{tSW, tW} {
		p := testPage{width: 4, height: 3, xres: 72, yres: 72, bpp: 8, bpc: 8, colorSpace: cs, fill: pixels(rows)}
		pages, err := renderBytes(t, PWG{}, pwgStream(t, p), 150)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		require.Equal(t, image.Rect(0, 0, 4, 3), pages[0].Bounds())
		for y, row := range rows {
			for x, v := range row {
				assert.Equal(t, gray(v), rgbAt(pages[0], x, y), "pixel %d,%d", x, y)
			}
		}
	}
}

func TestPWGRGB24(t *testing.T) {
	rows := [][]byte{
		{255, 0, 0, 255, 0, 0, 255, 0, 0, 0, 0, 255, 1, 2, 3},
		{9, 8, 7, 6, 5, 4, 3, 2, 1, 255, 255, 255, 255, 255, 255},
	}
	for _, cs := range []int{tSRGB, tRGB} {
		p := testPage{width: 5, height: 2, xres: 100, yres: 100, bpp: 24, bpc: 8, colorSpace: cs, fill: pixels(rows)}
		pages, err := renderBytes(t, PWG{}, pwgStream(t, p), 150)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		require.Equal(t, image.Rect(0, 0, 5, 2), pages[0].Bounds())
		for y, row := range rows {
			for x := 0; x < 5; x++ {
				assert.Equal(t, [3]uint8{row[3*x], row[3*x+1], row[3*x+2]}, rgbAt(pages[0], x, y), "pixel %d,%d", x, y)
			}
		}
	}
}

func TestPWG16Bits(t *testing.T) {
	// 16 bits par canal, big-endian : seul l'octet de poids fort compte.
	rgb := testPage{width: 2, height: 1, xres: 72, yres: 72, bpp: 48, bpc: 16, colorSpace: tSRGB,
		fill: pixels([][]byte{{0xff, 0x12, 0x80, 0x34, 0x00, 0x56, 0x10, 0, 0x20, 0, 0x30, 0}})}
	pages, err := renderBytes(t, PWG{}, pwgStream(t, rgb), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, [3]uint8{0xff, 0x80, 0x00}, rgbAt(pages[0], 0, 0))
	assert.Equal(t, [3]uint8{0x10, 0x20, 0x30}, rgbAt(pages[0], 1, 0))

	g := testPage{width: 2, height: 1, xres: 72, yres: 72, bpp: 16, bpc: 16, colorSpace: tSW,
		fill: pixels([][]byte{{0xab, 0xcd, 0x40, 0x00}})}
	pages, err = renderBytes(t, PWG{}, pwgStream(t, g), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, gray(0xab), rgbAt(pages[0], 0, 0))
	assert.Equal(t, gray(0x40), rgbAt(pages[0], 1, 0))
}

func TestPWGBlack1(t *testing.T) {
	// 10 pixels sur 2 octets : bit à 1 = noir, bit de poids fort à gauche.
	rows := [][]byte{
		{0b10100000, 0b11000000},
		{0b00000000, 0b01000000},
	}
	p := testPage{width: 10, height: 2, xres: 72, yres: 72, bpp: 1, bpc: 1, colorSpace: tK, fill: pixels(rows)}
	pages, err := renderBytes(t, PWG{}, pwgStream(t, p), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	require.Equal(t, image.Rect(0, 0, 10, 2), pages[0].Bounds())
	want := []string{"X.X.....XX", ".........X"}
	for y, row := range want {
		for x, ch := range row {
			exp := white
			if ch == 'X' {
				exp = black
			}
			assert.Equal(t, exp, rgbAt(pages[0], x, y), "pixel %d,%d", x, y)
		}
	}
}

func TestPWGFillToEndOfLine(t *testing.T) {
	// Paquet 128 : le reste de la ligne est blanc (0xff en RGB, 0 en noir K).
	rgb := append([]byte("RaS2"), pwgHeader(testPage{width: 3, height: 1, xres: 72, yres: 72, bpp: 24, bpc: 8, colorSpace: tSRGB})...)
	rgb = append(rgb, 0, 0, 1, 2, 3, 128)
	pages, err := renderBytes(t, PWG{}, rgb, 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, [3]uint8{1, 2, 3}, rgbAt(pages[0], 0, 0))
	assert.Equal(t, white, rgbAt(pages[0], 1, 0))
	assert.Equal(t, white, rgbAt(pages[0], 2, 0))

	k := append([]byte("RaS2"), pwgHeader(testPage{width: 16, height: 1, xres: 72, yres: 72, bpp: 1, bpc: 1, colorSpace: tK})...)
	k = append(k, 0, 0, 0xff, 128)
	pages, err = renderBytes(t, PWG{}, k, 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, black, rgbAt(pages[0], 7, 0))
	assert.Equal(t, white, rgbAt(pages[0], 8, 0))
}

func TestURFRGB24(t *testing.T) {
	p1 := testPage{width: 3, height: 2, xres: 100, bpp: 24, colorSpace: 1,
		fill: pixels([][]byte{{255, 0, 0, 0, 255, 0, 0, 0, 255}, {7, 7, 7, 7, 7, 7, 1, 2, 3}})}
	p2 := testPage{width: 2, height: 1, xres: 100, bpp: 24, colorSpace: 5,
		fill: pixels([][]byte{{10, 20, 30, 40, 50, 60}})}
	pages, err := renderBytes(t, URF{}, urfStream(t, 2, p1, p2), 150)
	require.NoError(t, err)
	require.Len(t, pages, 2)
	assert.Equal(t, image.Rect(0, 0, 3, 2), pages[0].Bounds())
	assert.Equal(t, [3]uint8{0, 255, 0}, rgbAt(pages[0], 1, 0))
	assert.Equal(t, [3]uint8{1, 2, 3}, rgbAt(pages[0], 2, 1))
	assert.Equal(t, image.Rect(0, 0, 2, 1), pages[1].Bounds())
	assert.Equal(t, [3]uint8{40, 50, 60}, rgbAt(pages[1], 1, 0))
}

func TestURFGray8(t *testing.T) {
	for _, cs := range []int{0, 4} {
		p := testPage{width: 3, height: 2, xres: 300, bpp: 8, colorSpace: cs,
			fill: pixels([][]byte{{0, 128, 255}, {5, 5, 6}})}
		// Nombre de pages 0 (comme Ghostscript) : lecture jusqu'à la fin du flux.
		pages, err := renderBytes(t, URF{}, urfStream(t, 0, p, p), 300)
		require.NoError(t, err)
		require.Len(t, pages, 2)
		assert.Equal(t, gray(128), rgbAt(pages[0], 1, 0))
		assert.Equal(t, gray(6), rgbAt(pages[1], 2, 1))
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return b
}

// Page de test : 208 × 104 px à 75 dpi, gauche rouge, haut droit bleu, bas droit blanc.
func TestPWGRealFixture(t *testing.T) {
	pages, err := renderBytes(t, PWG{}, readFixture(t, "page-rgb.pwg"), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, image.Rect(0, 0, 208, 104), pages[0].Bounds())
	assert.Equal(t, red, rgbAt(pages[0], 20, 50))
	assert.Equal(t, blue, rgbAt(pages[0], 180, 20))
	assert.Equal(t, white, rgbAt(pages[0], 180, 90))

	pages, err = renderBytes(t, PWG{}, readFixture(t, "page-black.pwg"), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, image.Rect(0, 0, 208, 104), pages[0].Bounds())
	assert.Equal(t, black, rgbAt(pages[0], 180, 20))
	assert.Equal(t, white, rgbAt(pages[0], 180, 90))
}

func TestURFRealFixture(t *testing.T) {
	pages, err := renderBytes(t, URF{}, readFixture(t, "page-rgb.urf"), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, image.Rect(0, 0, 208, 104), pages[0].Bounds())
	assert.Equal(t, red, rgbAt(pages[0], 20, 50))
	assert.Equal(t, blue, rgbAt(pages[0], 180, 20))
	assert.Equal(t, white, rgbAt(pages[0], 180, 90))

	pages, err = renderBytes(t, URF{}, readFixture(t, "page-gray.urf"), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, image.Rect(0, 0, 208, 104), pages[0].Bounds())
	assert.Equal(t, gray(0x82), rgbAt(pages[0], 20, 50))
	assert.Equal(t, gray(0x45), rgbAt(pages[0], 180, 20))
	assert.Equal(t, white, rgbAt(pages[0], 180, 90))
}

func TestRasterDownscale(t *testing.T) {
	// 42 × 8 px à 600 dpi, DPI 150 : facteur 4, sortie ceil(42/4) × 2 = 11 × 2.
	p := testPage{width: 42, height: 8, xres: 600, yres: 600, bpp: 8, bpc: 8, colorSpace: tSW,
		fill: func(y int, line []byte) {
			for x := range line {
				switch {
				case x < 4:
					line[x] = 0
				case x < 8:
					line[x] = byte(255 * ((x + y) % 2)) // damier : moyenne 127,5
				case x >= 40:
					line[x] = 100 // dernier bloc partiel (2 colonnes)
				default:
					line[x] = 255
				}
			}
		}}
	pages, err := renderBytes(t, PWG{}, pwgStream(t, p), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	require.Equal(t, image.Rect(0, 0, 11, 2), pages[0].Bounds())
	for y := 0; y < 2; y++ {
		assert.Equal(t, gray(0), rgbAt(pages[0], 0, y))
		assert.InDelta(t, 127.5, float64(rgbAt(pages[0], 1, y)[0]), 1)
		assert.Equal(t, gray(255), rgbAt(pages[0], 5, y))
		assert.Equal(t, gray(100), rgbAt(pages[0], 10, y))
	}

	// URF : même facteur, résolution unique.
	u := testPage{width: 8, height: 4, xres: 600, bpp: 24, colorSpace: 1,
		fill: func(_ int, line []byte) {
			for i := range line {
				line[i] = 200
			}
		}}
	pages, err = renderBytes(t, URF{}, urfStream(t, 1, u), 150)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, image.Rect(0, 0, 2, 1), pages[0].Bounds())
	assert.Equal(t, gray(200), rgbAt(pages[0], 1, 0))
}

// largePage est une page A4 à 600 dpi en RGB 24 bits (≈ 104 Mo non compressée),
// produite ligne par ligne dans un tube, jamais en entier en mémoire.
func largePage() testPage {
	return testPage{width: 4960, height: 7016, xres: 600, yres: 600, bpp: 24, bpc: 8, colorSpace: tSRGB,
		fill: func(y int, line []byte) {
			// Bandes de 64 px dont la couleur dépend de la ligne : peu de répétitions de lignes.
			for x := 0; x < len(line)/3; x++ {
				line[3*x] = byte(x / 64)
				line[3*x+1] = byte(y)
				line[3*x+2] = 0x40
			}
		}}
}

func TestRasterLargePageBoundedMemory(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		w := bufio.NewWriterSize(pw, 64<<10)
		p := largePage()
		_, err := w.WriteString("RaS2")
		if err == nil {
			_, err = w.Write(pwgHeader(p))
		}
		if err == nil {
			err = encodeLines(w, p, 3)
		}
		if err == nil {
			err = w.Flush()
		}
		pw.CloseWithError(err)
	}()
	in := render.Input{Open: func() (io.ReadCloser, error) { return pr, nil }, DPI: 150}
	c := &collector{}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := PWG{}.Render(context.Background(), in, c)
	runtime.ReadMemStats(&after)

	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	assert.Equal(t, image.Rect(0, 0, 1240, 1754), c.pages[0].Bounds())
	// Bloc (16, 0) : colonnes 64 à 67, toutes de rouge 1 ; lignes 0 à 3, vert moyen 1,5.
	px := rgbAt(c.pages[0], 16, 0)
	assert.Equal(t, uint8(1), px[0])
	assert.Equal(t, uint8(0x40), px[2])
	// Toutes les allocations cumulées (générateur compris) : le pic est forcément en dessous.
	allocated := after.TotalAlloc - before.TotalAlloc
	assert.Less(t, allocated, uint64(64<<20), "allocations : %d octets", allocated)
}

func TestRasterCorruptHeader(t *testing.T) {
	ok := testPage{width: 4, height: 2, xres: 72, yres: 72, bpp: 8, bpc: 8, colorSpace: tSW,
		fill: func(int, []byte) {}}
	with := func(f func(*testPage)) testPage {
		p := ok
		f(&p)
		return p
	}
	pwgWithHeader := func(p testPage) []byte {
		return append([]byte("RaS2"), pwgHeader(p)...)
	}
	cases := []struct {
		name string
		rd   render.Renderer
		data []byte
		msg  string
	}{
		{"pwg sans synchronisation", PWG{}, []byte("RaS3xxxx"), "synchronisation"},
		{"pwg vide", PWG{}, nil, "synchronisation"},
		{"pwg octets par ligne", PWG{}, pwgWithHeader(with(func(p *testPage) { p.bytesPerLine = 5 })), "octets par ligne"},
		{"pwg largeur nulle", PWG{}, pwgWithHeader(with(func(p *testPage) { p.width = 0 })), "dimensions"},
		{"pwg hauteur nulle", PWG{}, pwgWithHeader(with(func(p *testPage) { p.height = 0 })), "dimensions"},
		{"pwg largeur énorme", PWG{}, pwgWithHeader(with(func(p *testPage) { p.width = 100001 })), "dimensions"},
		{"pwg hauteur énorme", PWG{}, pwgWithHeader(with(func(p *testPage) { p.height = 100001 })), "dimensions"},
		{"pwg résolution nulle", PWG{}, pwgWithHeader(with(func(p *testPage) { p.xres = 0 })), "résolution"},
		{"pwg cmyk", PWG{}, pwgWithHeader(with(func(p *testPage) { p.colorSpace = tCMYK; p.bpp = 32 })), "espace colorimétrique non pris en charge : 6"},
		{"pwg bpp incohérent", PWG{}, pwgWithHeader(with(func(p *testPage) { p.bpp = 24 })), "espace colorimétrique non pris en charge : 18"},
		{"pwg sans page", PWG{}, []byte("RaS2"), "aucune page"},
		{"urf sans synchronisation", URF{}, []byte("UNIRASX\x00\x00\x00\x00\x01"), "synchronisation"},
		{"urf largeur énorme", URF{}, append([]byte("UNIRAST\x00\x00\x00\x00\x01"), urfHeader(with(func(p *testPage) { p.width = 200000 }))...), "dimensions"},
		{"urf cmyk", URF{}, append([]byte("UNIRAST\x00\x00\x00\x00\x01"), urfHeader(with(func(p *testPage) { p.colorSpace = 6; p.bpp = 32 }))...), "espace colorimétrique non pris en charge : 6"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pages, err := renderBytes(t, tc.rd, tc.data, 150)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.msg)
			assert.Empty(t, pages)
		})
	}
}

func TestRasterCorruptData(t *testing.T) {
	base := append([]byte("RaS2"), pwgHeader(testPage{width: 2, height: 2, xres: 72, yres: 72, bpp: 8, bpc: 8, colorSpace: tSW})...)
	// Paquet de répétition qui déborde de la ligne (3 pixels pour 2).
	_, err := renderBytes(t, PWG{}, append(append([]byte{}, base...), 0, 2, 9), 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "déborde")
	// Répétition de ligne au-delà de la hauteur.
	_, err = renderBytes(t, PWG{}, append(append([]byte{}, base...), 5, 1, 9), 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "hauteur")
}

func TestRasterTruncatedPage(t *testing.T) {
	p := testPage{width: 6, height: 5, xres: 72, yres: 72, bpp: 24, bpc: 8, colorSpace: tSRGB,
		fill: func(y int, line []byte) {
			for i := range line {
				line[i] = byte(i*7 + y*13)
			}
		}}
	full := pwgStream(t, p, p)
	one := len(pwgStream(t, p))

	// Seconde page coupée au milieu des données.
	pages, err := renderBytes(t, PWG{}, full[:len(full)-10], 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "page 2")
	assert.Len(t, pages, 1)

	// Seconde page coupée dans l'en-tête.
	pages, err = renderBytes(t, PWG{}, full[:one+100], 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "en-tête")
	assert.Len(t, pages, 1)

	// URF : 3 pages annoncées, 2 présentes.
	u := testPage{width: 2, height: 2, xres: 72, bpp: 8, colorSpace: 0, fill: func(int, []byte) {}}
	pages, err = renderBytes(t, URF{}, urfStream(t, 3, u, u), 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "page 3 annoncée")
	assert.Len(t, pages, 2)

	// URF : page coupée dans les données.
	data := urfStream(t, 2, u, u)
	pages, err = renderBytes(t, URF{}, data[:len(data)-1], 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "page 2")
	assert.Len(t, pages, 1)
}

func TestRasterStopsAtMaxPages(t *testing.T) {
	p := testPage{width: 2, height: 2, xres: 72, yres: 72, bpp: 8, bpc: 8, colorSpace: tSW, fill: func(int, []byte) {}}
	c := &collector{max: 1}
	err := PWG{}.Render(context.Background(), inputOf(pwgStream(t, p, p, p), 150), c)
	assert.ErrorIs(t, err, render.ErrMaxPages)
	assert.Len(t, c.pages, 1)
}

func TestRasterHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &collector{}
	err := PWG{}.Render(ctx, inputOf(pwgStream(t, largePage()), 150), c)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, c.pages)
}

func TestRasterOutputPixelsBounded(t *testing.T) {
	// En-tête maximal à basse résolution : la réduction au DPI ne suffit pas,
	// l'image de sortie reste bornée (facteur augmenté, proportions gardées).
	f := pageFormat{width: 100000, height: 100000, xres: 72, yres: 72, bitsPerPixel: 24, model: modelRGB}
	s := newScaler(f, 150)
	b := s.rgba.Bounds()
	assert.LessOrEqual(t, b.Dx()*b.Dy(), maxOutputPixels)
	assert.Equal(t, b.Dx(), b.Dy())

	// Le flux réel correspondant échoue proprement (données absentes).
	p := testPage{width: 100000, height: 100000, xres: 72, yres: 72, bpp: 24, bpc: 8, colorSpace: tSRGB}
	pages, err := renderBytes(t, PWG{}, append([]byte("RaS2"), pwgHeader(p)...), 150)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tronquées")
	assert.Empty(t, pages)

	// Une page A4 à 150 dpi n'est pas touchée.
	a4 := newScaler(pageFormat{width: 1240, height: 1754, xres: 150, yres: 150, bitsPerPixel: 8, model: modelGray}, 150)
	assert.Equal(t, image.Rect(0, 0, 1240, 1754), a4.gray.Bounds())
}
