package escpos

import (
	"context"
	"errors"
	"image"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/boombuler/barcode/qr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/render"
	"github.com/printpit/printpit/internal/store"
)

const (
	sESC = "\x1b"
	sGS  = "\x1d"
)

// collector recueille les pages émises par le moteur.
type collector struct{ pages []image.Image }

func (c *collector) Image(img image.Image) error {
	c.pages = append(c.pages, img)
	return nil
}

func (c *collector) PNG(io.Reader) error { return errors.New("PNG inattendu") }

// receipt renvoie un profil de ticket de largeur wmm à 203 dpi.
func receipt(wmm float64) printer.Printer {
	return printer.Printer{
		DefaultMedia: "roll",
		Media: []printer.Media{
			{Name: "roll", WidthMM: wmm},
		},
		Resolutions: []int{203},
	}
}

func runOn(t *testing.T, data string, p printer.Printer) (*collector, error) {
	t.Helper()
	c := &collector{}
	err := Renderer{}.Render(context.Background(), render.Input{
		Printer: p,
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil },
		DPI:     150,
	}, c)
	return c, err
}

func run(t *testing.T, data string) (*collector, error) {
	t.Helper()
	return runOn(t, data, receipt(80))
}

// onePage rend data, exige une seule page et aucune erreur.
func onePage(t *testing.T, data string) image.Image {
	t.Helper()
	c, err := run(t, data)
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	return c.pages[0]
}

func isBlack(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	return r == 0 && g == 0 && b == 0
}

// blackIn compte les pixels noirs de img.
func blackIn(img image.Image) (n int) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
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

func TestEscposTapeWidthFromProfile(t *testing.T) {
	for _, tc := range []struct {
		wmm  float64
		want int
	}{
		{80, 576},
		{58, 384},
		{57, 384},
	} {
		c, err := runOn(t, sESC+"@A\n", receipt(tc.wmm))
		require.NoError(t, err)
		require.Len(t, c.pages, 1)
		assert.Equal(t, tc.want, c.pages[0].Bounds().Dx(), "%v mm", tc.wmm)
	}
	c, err := runOn(t, "A\n", printer.Printer{})
	require.NoError(t, err)
	assert.Equal(t, 576, c.pages[0].Bounds().Dx(), "80 mm sans média")
}

func TestEscposTextStyles(t *testing.T) {
	normal := onePage(t, sESC+"@HELLO\n")
	bold := onePage(t, sESC+"@"+sESC+"E\x01HELLO\n")
	assert.Greater(t, blackIn(bold), blackIn(normal)*11/10, "le gras est plus épais")

	nb := blackBox(normal)
	assert.Equal(t, 0, nb.Min.X/12, "aligné à gauche par défaut")
	assert.LessOrEqual(t, nb.Max.X, 5*12+6)
	assert.Equal(t, 30, normal.Bounds().Dy(), "une ligne = interligne par défaut")

	wide := blackBox(onePage(t, sESC+"@"+sGS+"!\x10HELLO\n"))
	assert.InDelta(t, 2.0, float64(wide.Dx())/float64(nb.Dx()), 0.15, "double largeur ≈ ×2")
	tall := onePage(t, sESC+"@"+sESC+"!\x10HELLO\n")
	assert.InDelta(t, 2.0, float64(blackBox(tall).Dy())/float64(nb.Dy()), 0.2, "double hauteur ≈ ×2")
	assert.Equal(t, 48, tall.Bounds().Dy(), "la ligne grandit avec la police")

	fontB := blackBox(onePage(t, sESC+"@"+sESC+"M\x01HELLO\n"))
	assert.InDelta(t, 0.75, float64(fontB.Dx())/float64(nb.Dx()), 0.1, "police B : 9 points au lieu de 12")

	center := blackBox(onePage(t, sESC+"@"+sESC+"a\x01HELLO\n"))
	assert.InDelta(t, 576/2, (center.Min.X+center.Max.X)/2, 8, "centré")
	right := blackBox(onePage(t, sESC+"@"+sESC+"a\x02HELLO\n"))
	assert.Greater(t, right.Max.X, 576-12, "aligné à droite")
	assert.InDelta(t, nb.Dx(), right.Dx(), 1)

	under := onePage(t, sESC+"@"+sESC+"-\x02HELLO\n")
	assert.Equal(t, 23, blackBox(under).Max.Y-1, "soulignement en bas de cellule")
	inverse := onePage(t, sESC+"@"+sGS+"B\x01HELLO\n")
	assert.Greater(t, blackIn(inverse), 5*12*24/2, "inversé : fond noir")
}

func TestEscposLineWrap(t *testing.T) {
	img := onePage(t, sESC+"@"+strings.Repeat("X", 60)+"\n")
	assert.Equal(t, 60, img.Bounds().Dy(), "48 colonnes en police A : deux lignes")
}

func TestEscposCodepage(t *testing.T) {
	assert.Equal(t, '€', codePages[19].DecodeByte(0xD5))
	assert.Equal(t, 'é', codePages[2].DecodeByte(0x82))
	assert.Equal(t, '€', codePages[16].DecodeByte(0x80))

	var cp *charmap.Charmap
	p := newParser([]byte(sESC+"t\x13\xd5\n"), 576)
	p.onRune = func(r rune) { cp = p.cp; assert.Equal(t, '€', r) }
	require.NoError(t, p.run(context.Background(), &collector{}))
	assert.Equal(t, charmap.CodePage858, cp)

	// Le rendu du caractère est celui de la police partagée.
	got := onePage(t, sESC+"@"+sESC+"t\x13\xd5\n")
	want := image.NewGray(image.Rect(0, 0, 576, 30))
	for i := range want.Pix {
		want.Pix[i] = 0xff
	}
	drawChar(want, 0, 0, '€', style{magX: 1, magY: 1})
	assert.Equal(t, blackIn(want), blackIn(got))
	assert.Equal(t, blackBox(want), blackBox(got))

	// « € », « é », « à » laissent des pixels noirs, tous différents.
	seen := map[string]string{}
	for name, doc := range map[string]string{
		"€": sESC + "t\x13\xd5\n",
		"é": sESC + "t\x02\x82\n",
		"à": sESC + "t\x02\x85\n",
	} {
		img := onePage(t, doc).(*image.Gray)
		assert.Greater(t, blackIn(img), 10, "%s dessiné", name)
		key := string(img.SubImage(image.Rect(0, 0, 12, 24)).(*image.Gray).Pix)
		if other, dup := seen[key]; dup {
			t.Errorf("%s et %s ont le même rendu", name, other)
		}
		seen[key] = name
	}
}

func TestEscposRasterImage(t *testing.T) {
	// 16×8 points : damier de 4×4 points.
	var rows []byte
	for y := range 8 {
		if y/4%2 == 0 {
			rows = append(rows, 0xF0, 0xF0)
		} else {
			rows = append(rows, 0x0F, 0x0F)
		}
	}
	img := onePage(t, sESC+"@"+sGS+"v0\x00\x02\x00\x08\x00"+string(rows))
	assert.Equal(t, 8, img.Bounds().Dy())
	for y := range 8 {
		for x := range 16 {
			want := (x/4+y/4)%2 == 0
			assert.Equal(t, want, isBlack(img, x, y), "(%d,%d)", x, y)
		}
	}
	assert.Equal(t, image.Rect(0, 0, 16, 8), blackBox(img))

	// Double largeur et hauteur, centré.
	big := onePage(t, sESC+"@"+sESC+"a\x01"+sGS+"v0\x03\x02\x00\x08\x00"+string(rows))
	assert.Equal(t, image.Rect(576/2-16, 0, 576/2+16, 16), blackBox(big))
}

func TestEscposColumnImage(t *testing.T) {
	// ESC * 33 : 24 points par colonne, 4 colonnes pleines.
	img := onePage(t, sESC+"@"+sESC+"3\x18"+sESC+"*\x21\x04\x00"+strings.Repeat("\xff", 12)+"\n")
	assert.Equal(t, image.Rect(0, 0, 4, 24), blackBox(img))
	assert.Equal(t, 24, img.Bounds().Dy())
	// ESC * 0 : 8 points, colonnes ×2, rangées ×3.
	img = onePage(t, sESC+"@"+sESC+"*\x00\x02\x00\x81\x81\n")
	assert.True(t, isBlack(img, 0, 0))
	assert.True(t, isBlack(img, 3, 23))
	assert.False(t, isBlack(img, 0, 12))
	assert.Equal(t, image.Rect(0, 0, 4, 24), blackBox(img))
}

func TestEscposBarcodeAndQR(t *testing.T) {
	bc := render.Encode1D(render.Code128, "ABC123")
	require.NotNil(t, bc)
	img := onePage(t, sESC+"@"+sGS+"h\x32"+sGS+"w\x02"+sGS+"k\x49\x08{BABC123")
	box := blackBox(img)
	assert.Equal(t, 50, box.Dy())
	assert.Equal(t, bc.Bounds().Dx()*2, box.Dx())

	withText := onePage(t, sESC+"@"+sGS+"h\x32"+sGS+"H\x02"+sGS+"k\x04*AB12*\x00")
	assert.Equal(t, 50+24, withText.Bounds().Dy(), "texte HRI sous le code")
	assert.Greater(t, blackIn(withText), 0)

	for name, seq := range map[string]string{
		"EAN13": sGS + "k\x02" + "400638133393\x00",
		"UPC-A": sGS + "k\x41\x0b" + "03600029145",
	} {
		img := onePage(t, sESC+"@"+seq)
		assert.Equal(t, 162, blackBox(img).Dy(), name)
	}

	q := render.EncodeQR("https://printpit.dev", qr.M)
	require.NotNil(t, q)
	data := "https://printpit.dev"
	qrDoc := sESC + "@" + sESC + "a\x01" +
		sGS + "(k\x04\x001A2\x00" +
		sGS + "(k\x03\x001C\x05" +
		sGS + "(k\x03\x001E1" +
		sGS + "(k" + string(rune(len(data)+3)) + "\x001P0" + data +
		sGS + "(k\x03\x001Q0"
	img = onePage(t, qrDoc)
	n := q.Bounds().Dx() * 5
	box = blackBox(img)
	assert.Equal(t, n, box.Dx())
	assert.Equal(t, n, box.Dy())
	assert.InDelta(t, 576/2, (box.Min.X+box.Max.X)/2, 3, "QR centré")
}

func TestEscposQRBounds(t *testing.T) {
	// Taille de module plafonnée à 16, données > 7089 octets refusées.
	data := "x"
	img := onePage(t, sGS+"(k\x03\x001C\xff"+sGS+"(k\x04\x001P0"+data+sGS+"(k\x03\x001Q0")
	q := render.EncodeQR(data, qr.M)
	assert.Equal(t, q.Bounds().Dx()*16, blackBox(img).Dx())

	big := strings.Repeat("1", 7090)
	l := len(big) + 3
	c, err := run(t, "A\n"+sGS+"(k"+string([]byte{byte(l), byte(l >> 8)})+"1P0"+big+sGS+"(k\x03\x001Q0")
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Contains(t, w.Msg, "QR")
	assert.Len(t, c.pages, 1)
}

func TestEscposCutSplitsTickets(t *testing.T) {
	c, err := run(t, sESC+"@Ticket 1\n"+sGS+"V\x00Ticket 2\n"+sGS+"VB\x03"+sGS+"V\x01")
	require.NoError(t, err)
	require.Len(t, c.pages, 2, "deux coupes, la troisième sur ticket vide")
	assert.Equal(t, 30, c.pages[0].Bounds().Dy())
	assert.Equal(t, 33, c.pages[1].Bounds().Dy(), "GS V B n avance de n points avant la coupe")
}

func TestEscposNoCut(t *testing.T) {
	c, err := run(t, sESC+"@ligne 1\nligne 2")
	require.NoError(t, err)
	require.Len(t, c.pages, 1)
	assert.Equal(t, 60, c.pages[0].Bounds().Dy(), "la ligne en attente est imprimée")

	_, err = run(t, sESC+"@"+"\x10\x04\x01")
	require.Error(t, err, "aucun contenu")
	var w *render.Warning
	assert.False(t, errors.As(err, &w))
}

func TestEscposTruncatedSequence(t *testing.T) {
	doc := sESC + "@Avant\n" + sGS + "v0\x00\xff\xff\xff\xff\xaa\xbb"
	c, err := run(t, doc)
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Contains(t, w.Msg, "séquences tronquées : GS v 0")
	require.Len(t, c.pages, 1)

	// Toute coupure d'un document complet : jamais de panique.
	full := sESC + "@" + sESC + "!\x38" + sGS + "!\x77" + "Titre\n" + sESC + "t\x13\xd5" + sESC + "d\x02" +
		sGS + "v0\x01\x02\x00\x02\x00\xff\x00\xff\x00" +
		sESC + "*\x21\x02\x00\xff\xff\xff\xff\xff\xff\n" +
		sGS + "k\x49\x05{B123" + sGS + "k\x02" + "400638133393\x00" +
		sGS + "(k\x04\x001P0A" + sGS + "(k\x03\x001Q0" +
		sESC + "&\x03\x41\x41\x02\xff\xff\xff\xff\xff\xff" + sGS + "8L\x04\x00\x00\x000p01" +
		sGS + "VA\x10" + sESC + "p\x00\x10\x10" + "\x10\x04\x01" + sGS + "a\x00" + sGS + "r\x01"
	for i := range len(full) {
		_, _ = run(t, full[:i])
	}
	c, err = run(t, full)
	if err != nil {
		require.ErrorAs(t, err, &w, "seulement des avertissements")
		assert.Equal(t, "séquences ignorées : ESC &, GS 8 L", w.Msg)
	}
	assert.Len(t, c.pages, 1)
}

func TestEscposHostileDimensions(t *testing.T) {
	// GS ! 0xFF : agrandissement plafonné à 8×8.
	img := onePage(t, sGS+"!\xff"+"W\n")
	assert.Equal(t, 24*8, img.Bounds().Dy())
	assert.InDelta(t, 12*8, blackBox(img).Dx(), 12*8/4)

	// ESC * annonçant 65535 colonnes de 24 points pour 300 octets.
	c, err := run(t, sESC+"*\x21\xff\xff"+strings.Repeat("\xff", 300))
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "séquences tronquées : ESC *", w.Msg)
	require.Len(t, c.pages, 1)
	assert.Equal(t, image.Rect(0, 0, 100, 24), blackBox(c.pages[0]))

	// GS v 0 plus large que la bande, 65535 rangées annoncées pour 5000 octets.
	c, err = run(t, "\n"+sGS+"v0\x03\xff\x00\xff\xff"+strings.Repeat("\xff", 5000))
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "séquences tronquées : GS v 0", w.Msg)
	require.Len(t, c.pages, 1)
	assert.Equal(t, image.Rect(0, 30, 576, 30+5000/255*2), blackBox(c.pages[0]))

	// GS v 0 complet mais plus haut que le plafond de page.
	c, err = run(t, sGS+"v0\x00\x48\x00\x30\x75"+strings.Repeat("\x80", 72*30000))
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "ticket tronqué pour l'aperçu à 20000 points", w.Msg)
	require.Len(t, c.pages, 1)
	assert.Equal(t, image.Rect(0, 0, 576, maxTapeHeight), c.pages[0].Bounds())
}

func TestEscposUnknownListed(t *testing.T) {
	c, err := run(t, sESC+"@"+sESC+"Xhello\n"+sGS+"\x99"+sESC+"p\x00\x10\x10"+"\x10\x04\x01"+sGS+"a\x00"+sGS+"r\x01"+sGS+"L\x10\x00")
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "séquences ignorées : ESC X, GS 0x99, GS L", w.Msg)
	require.Len(t, c.pages, 1)
	assert.Greater(t, blackIn(c.pages[0]), 0, "le texte reste dessiné")
	assert.Equal(t, 30, c.pages[0].Bounds().Dy(), "les paramètres de GS L ne sont pas imprimés")
}

func TestEscposUnknownListBounded(t *testing.T) {
	var doc strings.Builder
	doc.WriteString("A\n")
	for i := range 100 {
		doc.WriteString(sESC + string([]byte{byte(0x80 + i)}))
	}
	_, err := run(t, doc.String())
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.True(t, strings.HasSuffix(w.Msg, " …"), w.Msg)
	assert.Equal(t, render.MaxListed, strings.Count(w.Msg, ",")+1)
}

func TestEscposMaxHeight(t *testing.T) {
	c, err := run(t, "A\n"+strings.Repeat(sESC+"d\xff", 1000)+"B\n"+sGS+"V\x00C\n")
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "ticket tronqué pour l'aperçu à 20000 points", w.Msg)
	require.Len(t, c.pages, 2, "la coupe suivante repart sur un ticket neuf")
	assert.Equal(t, 20000, c.pages[0].Bounds().Dy())
	assert.Equal(t, 30, c.pages[1].Bounds().Dy())
}

func TestEscposContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Renderer{}.Render(ctx, render.Input{
		Printer: receipt(80),
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("A\n")), nil },
	}, &collector{})
	assert.ErrorIs(t, err, context.Canceled)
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

func TestEscposMaxPagesPropagated(t *testing.T) {
	out := limitEmitter{}
	doc := strings.Repeat("A\n"+sGS+"V\x00", 5)
	err := Renderer{}.Render(context.Background(), render.Input{
		Printer: receipt(80),
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(doc)), nil },
	}, &out)
	assert.ErrorIs(t, err, render.ErrMaxPages)
	assert.Equal(t, 2, out.n)
}

func TestEscposLargeInputBounded(t *testing.T) {
	start := time.Now()
	c, err := run(t, strings.Repeat("A", 4<<20))
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	require.Len(t, c.pages, 1)
	assert.Equal(t, maxTapeHeight, c.pages[0].Bounds().Dy())
	assert.Less(t, time.Since(start), 10*time.Second)
}

// Le nombre de pages du travail est celui des tickets émis : la détection ne
// compte pas les tickets, la file reporte le compte du rendu.
func TestEscposQueueSetsPagesToTickets(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	ps := printer.NewService(st, bus)
	require.NoError(t, ps.Load(context.Background()))
	jobs := job.NewService(st, ps, bus, 1<<20, time.Now)
	reg := render.NewRegistry()
	reg.Register(printer.LangESCPOS, Renderer{})
	q := render.NewQueue(reg, jobs, ps, st, render.QueueOptions{
		Workers:  1,
		Timeout:  5 * time.Second,
		MaxPages: 200,
		DPI:      150,
	}, slog.New(slog.DiscardHandler))
	jobs.SetRenderer(q)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = q.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	doc := sESC + "@Ticket 1\n" + sGS + "V\x00Ticket 2\n" + sGS + "VA\x03Ticket 3\n" + sGS + "V\x01"
	j, err := jobs.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "p",
		Protocol:    "raw",
		ClientAddr:  "127.0.0.1:1",
		Body:        strings.NewReader(doc),
	})
	require.NoError(t, err)
	require.Equal(t, printer.LangESCPOS, j.Language)
	assert.Equal(t, 0, j.Pages, "la détection ne compte pas les tickets")

	var got job.Job
	require.Eventually(t, func() bool {
		got, err = jobs.Get(context.Background(), j.ID)
		require.NoError(t, err)
		return got.RenderStatus != job.RenderPending
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Empty(t, got.RenderError)
	assert.Equal(t, 3, got.Pages)
}

func TestEscposCancelDuringCostlyCommands(t *testing.T) {
	digits := strings.Repeat("7", render.MaxQRData)
	l := len(digits) + 3
	store := sGS + "(k" + string([]byte{byte(l), byte(l >> 8)}) + "1P0" + digits
	print := sGS + "(k\x03\x001Q0"
	for name, doc := range map[string]string{
		// QR mémorisé une fois, imprimé 300 fois : encodé une seule fois.
		"impressions": sGS + "(k\x03\x001E0" + store + strings.Repeat(print, 300),
		// Stocké puis imprimé 300 fois : 300 encodages, interrompus par ctx.
		"stockages": sGS + "(k\x03\x001E0" + sGS + "(k\x03\x001C\x01" + strings.Repeat(store+print, 300),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			start := time.Now()
			err := Renderer{}.Render(ctx, render.Input{
				Printer: receipt(80),
				Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(doc)), nil },
			}, &collector{})
			assert.Less(t, time.Since(start), time.Second, "rendu interrompu à temps")
			if err != nil {
				var w *render.Warning
				if !errors.As(err, &w) {
					assert.ErrorIs(t, err, context.DeadlineExceeded)
				}
			}
		})
	}
}

func TestEscposFeedAfterPendingLine(t *testing.T) {
	assert.Equal(t, 30+2*30, onePage(t, "A"+sESC+"d\x02").Bounds().Dy(), "ESC d : ligne puis n lignes")
	assert.Equal(t, 30+10, onePage(t, "A"+sESC+"J\x0a").Bounds().Dy(), "ESC J : ligne puis n points")
	assert.Equal(t, 30+10+30, onePage(t, "A\n"+sESC+"J\x0aB\n").Bounds().Dy(), "sans ligne en attente : avance seule")
}

func TestEscposResetClearsQR(t *testing.T) {
	doc := sGS + "(k\x03\x001C\x10" + sGS + "(k\x04\x001P0x" + sESC + "@" + sGS + "(k\x03\x001Q0" + "A\n"
	img := onePage(t, doc)
	assert.Equal(t, 30, img.Bounds().Dy(), "ESC @ efface le QR mémorisé")
	img = onePage(t, sGS+"(k\x03\x001C\x10"+sESC+"@"+sGS+"(k\x04\x001P0x"+sGS+"(k\x03\x001Q0")
	q := render.EncodeQR("x", qr.M)
	assert.Equal(t, q.Bounds().Dx()*3, blackBox(img).Dx(), "module par défaut après ESC @")
}

func TestEscposUnknownDLESkipsTwoBytes(t *testing.T) {
	c, err := run(t, "\x10\x99A\n")
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "séquences ignorées : DLE 0x99", w.Msg)
	assert.Equal(t, blackIn(onePage(t, "A\n")), blackIn(c.pages[0]), "l'octet suivant DLE n'est pas imprimé")
}
