package render_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/render"
	"github.com/printpit/printpit/internal/store"
)

// rendererFunc adapte une fonction en render.Renderer.
type rendererFunc func(ctx context.Context, in render.Input, out render.Emitter) error

func (f rendererFunc) Render(ctx context.Context, in render.Input, out render.Emitter) error {
	return f(ctx, in, out)
}

// testEnv regroupe les dépendances réelles d'une file de rendu.
type testEnv struct {
	dir      string
	st       *store.Store
	bus      *events.Bus
	printers *printer.Service
	jobs     *job.Service
	reg      *render.Registry
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	ps := printer.NewService(st, bus)
	require.NoError(t, ps.Load(context.Background()))
	return &testEnv{
		dir:      dir,
		st:       st,
		bus:      bus,
		printers: ps,
		jobs:     job.NewService(st, ps, bus, 1<<20, time.Now),
		reg:      render.NewRegistry(),
	}
}

// queue crée une file branchée sur le service des travaux, sans la démarrer.
func (e *testEnv) queue(opt render.QueueOptions) *render.Queue {
	q := render.NewQueue(e.reg, e.jobs, e.printers, e.st, opt, slog.New(slog.DiscardHandler))
	e.jobs.SetRenderer(q)
	return q
}

// start démarre la file ; elle est arrêtée (et attendue) à la fin du test.
func start(t *testing.T, q *render.Queue) {
	t.Helper()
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
}

func defaultOptions() render.QueueOptions {
	return render.QueueOptions{
		Workers:  1,
		Timeout:  5 * time.Second,
		MaxPages: 200,
		DPI:      150,
	}
}

func (e *testEnv) ingest(t *testing.T, body string) job.Job {
	t.Helper()
	j, err := e.jobs.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "p",
		Protocol:    "raw",
		ClientAddr:  "127.0.0.1:1",
		Body:        strings.NewReader(body),
	})
	require.NoError(t, err)
	return j
}

// waitRendered attend la fin du rendu (statut différent de pending).
func (e *testEnv) waitRendered(t *testing.T, id string) job.Job {
	t.Helper()
	var got job.Job
	require.Eventually(t, func() bool {
		j, err := e.jobs.Get(context.Background(), id)
		require.NoError(t, err)
		got = j
		return j.RenderStatus != job.RenderPending
	}, 5*time.Second, 10*time.Millisecond)
	return got
}

func (e *testEnv) pagePath(id string, n int) string {
	return filepath.Join(e.dir, "jobs", id, "render", strconv.Itoa(n)+".png")
}

func testImage() image.Image {
	img := image.NewGray(image.Rect(0, 0, 4, 3))
	img.SetGray(1, 1, color.Gray{Y: 0x80})
	return img
}

func TestQueueRendersPages(t *testing.T) {
	e := newTestEnv(t)
	var gotDPI, gotMax int
	var gotRaw []byte
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		gotDPI = in.DPI
		gotMax = in.MaxPages
		rc, err := in.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		if gotRaw, err = io.ReadAll(rc); err != nil {
			return err
		}
		if err := out.Image(testImage()); err != nil {
			return err
		}
		return out.Image(testImage())
	}))
	q := e.queue(defaultOptions())
	ch, cancel := e.bus.Subscribe(16)
	defer cancel()
	start(t, q)

	j := e.ingest(t, "bonjour")
	assert.True(t, j.Renderable)
	assert.Equal(t, job.RenderPending, j.RenderStatus)

	got := e.waitRendered(t, j.ID)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Empty(t, got.RenderError)
	assert.Equal(t, 2, got.Pages)
	assert.Equal(t, 150, gotDPI)
	assert.Equal(t, 200, gotMax)
	assert.Equal(t, "bonjour", string(gotRaw))

	for n := 1; n <= 2; n++ {
		rc, err := e.st.OpenPage(j.ID, n)
		require.NoError(t, err)
		img, err := png.Decode(rc)
		_ = rc.Close()
		require.NoError(t, err)
		assert.Equal(t, image.Rect(0, 0, 4, 3), img.Bounds())
	}
	_, err := e.st.OpenPage(j.ID, 3)
	assert.ErrorIs(t, err, store.ErrNotFound)

	// Un événement job.updated porte le résultat du rendu.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type != events.JobUpdated {
				continue
			}
			uj, ok := ev.Data.(job.Job)
			require.True(t, ok)
			assert.Equal(t, j.ID, uj.ID)
			assert.Equal(t, job.RenderDone, uj.RenderStatus)
			assert.Equal(t, 2, uj.Pages)
			return
		case <-deadline:
			t.Fatal("aucun événement job.updated")
		}
	}
}

func TestQueueRecoversPanic(t *testing.T) {
	e := newTestEnv(t)
	e.reg.Register(printer.LangText, rendererFunc(func(context.Context, render.Input, render.Emitter) error {
		panic("boum")
	}))
	start(t, e.queue(defaultOptions()))

	j := e.ingest(t, "bonjour")
	got := e.waitRendered(t, j.ID)
	assert.Equal(t, job.RenderFailed, got.RenderStatus)
	assert.Equal(t, "erreur interne du moteur de rendu : boum", got.RenderError)
	assert.Equal(t, job.StatusCompleted, got.Status)
}

func TestQueueTimeout(t *testing.T) {
	e := newTestEnv(t)
	release := make(chan struct{})
	late := make(chan error, 1)
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		rc, err := in.Open()
		if err != nil {
			return err
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(b) == "lent" {
			// Moteur qui ignore son contexte : il doit être abandonné.
			<-release
			late <- out.Image(testImage())
			return nil
		}
		return out.Image(testImage())
	}))
	opt := defaultOptions()
	opt.Timeout = 100 * time.Millisecond
	start(t, e.queue(opt))

	slow := e.ingest(t, "lent")
	fast := e.ingest(t, "rapide")

	got := e.waitRendered(t, slow.ID)
	assert.Equal(t, job.RenderFailed, got.RenderStatus)
	assert.Equal(t, "Délai de rendu dépassé (100ms)", got.RenderError)

	// Le worker unique est passé au travail suivant.
	got = e.waitRendered(t, fast.ID)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 1, got.Pages)

	// Résultat tardif du moteur abandonné : page refusée, statut inchangé.
	close(release)
	select {
	case err := <-late:
		assert.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("le moteur abandonné n'a pas émis")
	}
	assert.NoFileExists(t, e.pagePath(slow.ID, 1))
	got, err := e.jobs.Get(context.Background(), slow.ID)
	require.NoError(t, err)
	assert.Equal(t, job.RenderFailed, got.RenderStatus)
	assert.Equal(t, 0, got.Pages)
}

// Suppression pendant une rafale d'émissions : suppression sans erreur,
// aucun dossier ni ligne restants.
func TestQueueDeleteDuringEmitBurst(t *testing.T) {
	e := newTestEnv(t)
	started := make(chan struct{}, 1)
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		rc, err := in.Open()
		if err != nil {
			return err
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(b) != "rafale" {
			return out.Image(testImage())
		}
		for n := 0; ; n++ {
			if err := out.Image(testImage()); err != nil {
				return err
			}
			if n == 5 {
				started <- struct{}{}
			}
		}
	}))
	opt := defaultOptions()
	opt.MaxPages = 1 << 30
	start(t, e.queue(opt))

	for i := range 20 {
		j := e.ingest(t, "rafale")
		<-started
		require.NoError(t, e.jobs.Delete(context.Background(), j.ID), "essai %d", i)
		// Worker unique : le travail suivant rendu prouve que celui-ci est traité.
		next := e.ingest(t, "suivant")
		assert.Equal(t, job.RenderDone, e.waitRendered(t, next.ID).RenderStatus)
		_, err := os.Stat(filepath.Join(e.dir, "jobs", j.ID))
		require.True(t, os.IsNotExist(err), "essai %d : dossier restant", i)
		_, err = e.jobs.Get(context.Background(), j.ID)
		require.ErrorIs(t, err, store.ErrNotFound)
		require.NoError(t, e.jobs.Delete(context.Background(), next.ID))
	}
	_, total, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Equal(t, 0, total)
}

func TestQueueMaxPages(t *testing.T) {
	e := newTestEnv(t)
	var emitted []error
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		for range 5 {
			err := out.Image(testImage())
			emitted = append(emitted, err)
			if err != nil {
				return err
			}
		}
		return nil
	}))
	opt := defaultOptions()
	opt.MaxPages = 3
	start(t, e.queue(opt))

	j := e.ingest(t, "bonjour")
	got := e.waitRendered(t, j.ID)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 3, got.Pages)
	assert.Equal(t, "Rendu limité aux 3 premières pages", got.RenderError)
	require.Len(t, emitted, 4)
	assert.ErrorIs(t, emitted[3], render.ErrMaxPages)
	for n := 1; n <= 3; n++ {
		assert.FileExists(t, e.pagePath(j.ID, n))
	}
	assert.NoFileExists(t, e.pagePath(j.ID, 4))
}

func TestQueueWarningKeepsPages(t *testing.T) {
	e := newTestEnv(t)
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		if err := out.Image(testImage()); err != nil {
			return err
		}
		return fmt.Errorf("moteur : %w", &render.Warning{Msg: "commandes ignorées : GG"})
	}))
	start(t, e.queue(defaultOptions()))

	j := e.ingest(t, "bonjour")
	got := e.waitRendered(t, j.ID)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 1, got.Pages)
	assert.Equal(t, "commandes ignorées : GG", got.RenderError)
	assert.FileExists(t, e.pagePath(j.ID, 1))
}

func TestQueueRequeuesPendingOnStart(t *testing.T) {
	e := newTestEnv(t)
	var mu sync.Mutex
	calls := map[string]int{}
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		mu.Lock()
		calls[in.Job.ID]++
		mu.Unlock()
		return out.Image(testImage())
	}))
	// Première instance : les travaux sont mis en file mais la file ne tourne
	// jamais (arrêt brutal avant le rendu).
	e.queue(defaultOptions())
	a := e.ingest(t, "a")
	b := e.ingest(t, "b")
	assert.Equal(t, job.RenderPending, a.RenderStatus)

	// Seconde instance : le balayage de démarrage reprend les travaux pending.
	opt := defaultOptions()
	opt.Workers = 2
	start(t, e.queue(opt))
	for _, id := range []string{a.ID, b.ID} {
		got := e.waitRendered(t, id)
		assert.Equal(t, job.RenderDone, got.RenderStatus)
		assert.Equal(t, 1, got.Pages)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, map[string]int{a.ID: 1, b.ID: 1}, calls)
}

func TestQueueJobDeletedDuringRender(t *testing.T) {
	e := newTestEnv(t)
	started := make(chan string, 1)
	resume := make(chan struct{})
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		if in.Job.ID == "" {
			return errors.New("travail vide")
		}
		rc, err := in.Open()
		if err != nil {
			return err
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(b) != "supprimé" {
			return out.Image(testImage())
		}
		if err := out.Image(testImage()); err != nil {
			return err
		}
		started <- in.Job.ID
		<-resume
		return out.Image(testImage())
	}))
	start(t, e.queue(defaultOptions()))

	doomed := e.ingest(t, "supprimé")
	id := <-started
	require.Equal(t, doomed.ID, id)
	require.NoError(t, e.jobs.Delete(context.Background(), id))
	close(resume)

	// Worker unique : le travail suivant rendu prouve que le premier est traité.
	next := e.ingest(t, "suivant")
	assert.Equal(t, job.RenderDone, e.waitRendered(t, next.ID).RenderStatus)

	_, err := os.Stat(filepath.Join(e.dir, "jobs", id))
	assert.True(t, os.IsNotExist(err), "aucun dossier orphelin : %v", err)
	_, err = e.jobs.Get(context.Background(), id)
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, total, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
}

func TestQueueRawUntouched(t *testing.T) {
	e := newTestEnv(t)
	corrupt := rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		if err := out.Image(testImage()); err != nil {
			return err
		}
		return errors.New("données corrompues")
	})
	e.reg.Register(printer.LangBinary, corrupt)
	start(t, e.queue(defaultOptions()))

	body := "contenu\x00brut\r\n\xff à conserver"
	j := e.ingest(t, body)
	require.Equal(t, printer.LangBinary, j.Language)
	got := e.waitRendered(t, j.ID)
	assert.Equal(t, job.RenderFailed, got.RenderStatus)
	assert.Equal(t, "données corrompues", got.RenderError)
	assert.NoFileExists(t, e.pagePath(j.ID, 1), "un rendu échoué n'expose aucune page")
	assert.Equal(t, j.Status, got.Status)
	assert.Equal(t, j.Size, got.Size)
	assert.Equal(t, j.Truncated, got.Truncated)
	assert.Equal(t, j.Reason, got.Reason)

	rc, err := e.jobs.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.True(t, bytes.Equal([]byte(body), raw), "brut identique octet pour octet")
}

func TestQueueRerenderRemovesStalePages(t *testing.T) {
	e := newTestEnv(t)
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		return out.Image(testImage())
	}))
	e.queue(defaultOptions())
	j := e.ingest(t, "bonjour")
	// Pages résiduelles d'un essai interrompu.
	for n := 1; n <= 3; n++ {
		require.NoError(t, e.st.WritePage(j.ID, n, strings.NewReader("ancien")))
	}

	start(t, e.queue(defaultOptions()))
	got := e.waitRendered(t, j.ID)
	assert.Equal(t, 1, got.Pages)
	assert.FileExists(t, e.pagePath(j.ID, 1))
	assert.NoFileExists(t, e.pagePath(j.ID, 2))
	assert.NoFileExists(t, e.pagePath(j.ID, 3))
}

func TestRegistry(t *testing.T) {
	reg := render.NewRegistry()
	assert.False(t, reg.Renderable(printer.LangZPL))
	reg.Register(printer.LangZPL, rendererFunc(func(context.Context, render.Input, render.Emitter) error { return nil }))
	assert.True(t, reg.Renderable(printer.LangZPL))
	assert.False(t, reg.Renderable(printer.LangPDF))
}

// Plus de travaux en attente que l'ancienne capacité de la file (1024) :
// aucun ne doit rester « pending » jusqu'au redémarrage.
func TestQueueOverflowAllRendered(t *testing.T) {
	e := newTestEnv(t)
	gate := make(chan struct{})
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		<-gate // le premier rendu bloque la file pendant les mises en file
		return out.Image(testImage())
	}))
	start(t, e.queue(defaultOptions()))

	const n = 1100
	ids := make([]string, 0, n)
	for i := range n {
		ids = append(ids, e.ingest(t, fmt.Sprintf("travail %d", i)).ID)
	}
	close(gate)
	require.Eventually(t, func() bool {
		pending, _, err := e.jobs.List(context.Background(), job.Filter{RenderStatus: job.RenderPending})
		require.NoError(t, err)
		return len(pending) == 0
	}, 30*time.Second, 50*time.Millisecond)
	_, total, err := e.jobs.List(context.Background(), job.Filter{RenderStatus: job.RenderDone})
	require.NoError(t, err)
	assert.Equal(t, n, total)
}

// Rendu limité et avertissement du moteur : les deux messages sont gardés.
func TestQueueMaxPagesWithWarning(t *testing.T) {
	e := newTestEnv(t)
	e.reg.Register(printer.LangText, rendererFunc(func(ctx context.Context, in render.Input, out render.Emitter) error {
		// Le moteur poursuit après le plafond puis signale un avertissement.
		for range 3 {
			if err := out.Image(testImage()); err != nil && !errors.Is(err, render.ErrMaxPages) {
				return err
			}
		}
		return &render.Warning{Msg: "commandes ignorées : GG"}
	}))
	opt := defaultOptions()
	opt.MaxPages = 2
	start(t, e.queue(opt))

	j := e.ingest(t, "bonjour")
	got := e.waitRendered(t, j.ID)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 2, got.Pages)
	assert.Equal(t, "Rendu limité aux 2 premières pages ; commandes ignorées : GG", got.RenderError)
}
