package job_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
)

// fakePrinters est un PrinterLookup minimal qui garde le callback de levée de panne.
type fakePrinters struct {
	mu      sync.Mutex
	faults  map[string]*printer.Fault
	cleared func(string)
}

func (f *fakePrinters) Get(slug string) (printer.Printer, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return printer.Printer{Slug: slug, Fault: f.faults[slug]}, true
}

// setFault pose une panne ; clearFault la retire puis appelle le callback, comme printer.Service.
func (f *fakePrinters) setFault(slug string, ft *printer.Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.faults == nil {
		f.faults = map[string]*printer.Fault{}
	}
	f.faults[slug] = ft
}

func (f *fakePrinters) clearFault(slug string) {
	f.setFault(slug, nil)
	f.cleared(slug)
}

func (f *fakePrinters) OnFaultCleared(fn func(string)) { f.cleared = fn }

func newService(t *testing.T, max int64) (*job.Service, *store.Store, *events.Bus, *fakePrinters) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	fp := &fakePrinters{}
	return job.NewService(st, fp, bus, max, time.Now), st, bus, fp
}

func TestIngestCompleted(t *testing.T) {
	svc, st, bus, _ := newService(t, 1<<20)
	ch, cancel := bus.Subscribe(8)
	defer cancel()

	body := "^XA^FDa^XZ^XA^FDb^XZ"
	j, err := svc.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "zebra",
		Protocol:    "raw",
		ClientAddr:  "10.0.0.1:1234",
		Attributes:  map[string]string{"k": "v"},
		Body:        strings.NewReader(body),
	})
	require.NoError(t, err)

	assert.Equal(t, job.StatusCompleted, j.Status)
	assert.Equal(t, 2, j.Pages)
	assert.Equal(t, printer.LangZPL, j.Language)
	assert.Equal(t, int64(len(body)), j.Size)
	assert.NotNil(t, j.CompletedAt)
	assert.False(t, j.Renderable)
	assert.Equal(t, "v", j.Attributes["k"])

	select {
	case e := <-ch:
		assert.Equal(t, events.JobCreated, e.Type)
		assert.Equal(t, j.ID, e.Data.(job.Job).ID)
	case <-time.After(2 * time.Second):
		t.Fatal("pas d'événement job.created")
	}

	rc, err := st.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, body, string(got))
}

func TestIngestHeldThenReleased(t *testing.T) {
	svc, _, bus, fp := newService(t, 1<<20)
	fp.setFault("p", &printer.Fault{Type: printer.FaultPaused})
	j, err := svc.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "p",
		Protocol:    "raw",
		Body:        strings.NewReader("hello"),
		Fault:       &printer.Fault{Type: printer.FaultPaused},
	})
	require.NoError(t, err)
	assert.Equal(t, job.StatusHeld, j.Status)
	assert.Equal(t, "En pause", j.Reason)
	assert.Nil(t, j.CompletedAt)

	ch, cancel := bus.Subscribe(8)
	defer cancel()
	require.NotNil(t, fp.cleared, "OnFaultCleared doit être enregistré à la construction")
	fp.clearFault("p")

	got, err := svc.Get(context.Background(), j.ID)
	require.NoError(t, err)
	assert.Equal(t, job.StatusCompleted, got.Status)
	require.NotNil(t, got.CompletedAt)
	e := <-ch
	assert.Equal(t, events.JobUpdated, e.Type)
}

func TestIngestFaultReasons(t *testing.T) {
	cases := map[printer.FaultType]string{
		printer.FaultMediaEmpty: "Papier vide",
		printer.FaultDoorOpen:   "Capot ouvert",
	}
	svc, _, _, fp := newService(t, 1<<20)
	for ft, reason := range cases {
		fp.setFault("p", &printer.Fault{Type: ft})
		j, err := svc.Ingest(context.Background(), job.IngestRequest{
			PrinterSlug: "p",
			Body:        strings.NewReader("x"),
			Fault:       &printer.Fault{Type: ft},
		})
		require.NoError(t, err)
		assert.Equal(t, job.StatusHeld, j.Status)
		assert.Equal(t, reason, j.Reason)
	}
}

func TestIngestRejected(t *testing.T) {
	svc, _, _, _ := newService(t, 1<<20)
	j, err := svc.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "p",
		Body:        strings.NewReader("x"),
		Fault:       &printer.Fault{Type: printer.FaultReject, IPPStatus: "server-error-busy"},
	})
	require.NoError(t, err)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, "Refusé (panne simulée) : server-error-busy", j.Reason)
	assert.NotNil(t, j.CompletedAt)

	j, err = svc.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "p",
		Body:        strings.NewReader("x"),
		Fault:       &printer.Fault{Type: printer.FaultReject},
	})
	require.NoError(t, err)
	assert.Equal(t, "Refusé (panne simulée)", j.Reason)
}

func TestIngestTooLargeIsMarked(t *testing.T) {
	svc, st, _, _ := newService(t, 8)
	j, err := svc.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "p",
		Body:        strings.NewReader(strings.Repeat("a", 20)),
	})
	require.NoError(t, err)
	assert.True(t, j.Truncated)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Contains(t, j.Reason, "8")
	assert.Equal(t, "Travail trop volumineux (> 8 octets), contenu tronqué", j.Reason)
	assert.Equal(t, int64(8), j.Size)

	rc, err := st.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Len(t, got, 8)
}

func TestWaitExistingAndFuture(t *testing.T) {
	svc, _, _, _ := newService(t, 1<<20)
	ctx := context.Background()
	since := time.Now().Add(-time.Minute)

	// Travail déjà présent : retour immédiat.
	existing, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("a")})
	require.NoError(t, err)
	got, err := svc.Wait(ctx, job.Filter{Printer: "p"}, since)
	require.NoError(t, err)
	assert.Equal(t, existing.ID, got.ID)

	// Travail à venir : Ingest concurrent d'une autre imprimante ignoré, puis celui attendu.
	since = time.Now().Add(time.Second)
	done := make(chan job.Job, 1)
	go func() {
		j, _ := svc.Wait(ctx, job.Filter{Printer: "q"}, since)
		done <- j
	}()
	time.Sleep(100 * time.Millisecond)
	// Les dates injectées sont celles de time.Now : on dépasse since en attendant.
	time.Sleep(time.Second)
	_, err = svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("b")})
	require.NoError(t, err)
	want, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "q", Body: strings.NewReader("c")})
	require.NoError(t, err)
	select {
	case j := <-done:
		assert.Equal(t, want.ID, j.ID)
	case <-time.After(3 * time.Second):
		t.Fatal("Wait n'a pas rendu")
	}

	// Contexte expiré.
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = svc.Wait(tctx, job.Filter{Printer: "none"}, time.Now())
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestDeleteEvents(t *testing.T) {
	svc, _, bus, _ := newService(t, 1<<20)
	ctx := context.Background()
	j, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("a")})
	require.NoError(t, err)
	ch, cancel := bus.Subscribe(8)
	defer cancel()

	require.NoError(t, svc.Delete(ctx, j.ID))
	e := <-ch
	assert.Equal(t, events.JobDeleted, e.Type)
	assert.Equal(t, j.ID, e.Data)

	require.NoError(t, svc.DeleteAll(ctx))
	assert.Equal(t, events.JobsCleared, (<-ch).Type)
}

func TestFaultClearedDuringBodyRead(t *testing.T) {
	svc, _, _, fp := newService(t, 1<<20)
	fp.setFault("p", &printer.Fault{Type: printer.FaultPaused})
	pr, pw := io.Pipe()

	type res struct {
		j   job.Job
		err error
	}
	out := make(chan res, 1)
	go func() {
		j, err := svc.Ingest(context.Background(), job.IngestRequest{
			PrinterSlug: "p",
			Body:        pr,
			Fault:       &printer.Fault{Type: printer.FaultPaused},
		})
		out <- res{j, err}
	}()
	_, err := pw.Write([]byte("abc"))
	require.NoError(t, err)

	// Levée de la panne pendant que le corps est encore ouvert.
	fp.clearFault("p")
	require.NoError(t, pw.Close())

	r := <-out
	require.NoError(t, r.err)
	got, err := svc.Get(context.Background(), r.j.ID)
	require.NoError(t, err)
	assert.Equal(t, job.StatusCompleted, got.Status)
	assert.NotNil(t, got.CompletedAt)
}

func TestWaitCompletedSeesRelease(t *testing.T) {
	svc, _, _, fp := newService(t, 1<<20)
	ctx := context.Background()
	fp.setFault("p", &printer.Fault{Type: printer.FaultPaused})
	held, err := svc.Ingest(ctx, job.IngestRequest{
		PrinterSlug: "p",
		Body:        strings.NewReader("a"),
		Fault:       &printer.Fault{Type: printer.FaultPaused},
	})
	require.NoError(t, err)
	require.Equal(t, job.StatusHeld, held.Status)

	done := make(chan job.Job, 1)
	go func() {
		j, _ := svc.Wait(ctx, job.Filter{Printer: "p", Status: job.StatusCompleted}, held.ReceivedAt)
		done <- j
	}()
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, svc.ReleaseHeld(ctx, "p"))

	select {
	case j := <-done:
		assert.Equal(t, held.ID, j.ID)
		assert.Equal(t, job.StatusCompleted, j.Status)
	case <-time.After(2 * time.Second):
		t.Fatal("Wait n'a pas vu la libération")
	}
}

// failingStore échoue sur UpdateJob pour un identifiant donné.
type failingStore struct {
	job.Store
	failID string
}

func (f failingStore) UpdateJob(ctx context.Context, j job.Job) error {
	if j.ID == f.failID {
		return errors.New("échec simulé")
	}
	return f.Store.UpdateJob(ctx, j)
}

func (f failingStore) UpdateJobIfStatus(ctx context.Context, j job.Job, from job.Status) (bool, error) {
	if j.ID == f.failID {
		return false, errors.New("échec simulé")
	}
	return f.Store.UpdateJobIfStatus(ctx, j, from)
}

func TestReleaseHeldContinuesOnError(t *testing.T) {
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	fp := &fakePrinters{}
	fp.setFault("p", &printer.Fault{Type: printer.FaultPaused})
	ctx := context.Background()

	base := job.NewService(st, fp, events.NewBus(), 1<<20, time.Now)
	var ids []string
	for range 3 {
		j, err := base.Ingest(ctx, job.IngestRequest{
			PrinterSlug: "p",
			Body:        strings.NewReader("a"),
			Fault:       &printer.Fault{Type: printer.FaultPaused},
		})
		require.NoError(t, err)
		ids = append(ids, j.ID)
	}

	svc := job.NewService(failingStore{Store: st, failID: ids[1]}, fp, events.NewBus(), 1<<20, time.Now)
	err = svc.ReleaseHeld(ctx, "p")
	require.Error(t, err)
	assert.Contains(t, err.Error(), ids[1])

	for i, id := range ids {
		got, err := st.GetJob(ctx, id)
		require.NoError(t, err)
		if i == 1 {
			assert.Equal(t, job.StatusHeld, got.Status)
		} else {
			assert.Equal(t, job.StatusCompleted, got.Status)
		}
	}
}

func ingestOne(t *testing.T, svc *job.Service, req job.IngestRequest) job.Job {
	t.Helper()
	req.PrinterSlug, req.Protocol, req.Body = "p", "raw", strings.NewReader("^XA^XZ")
	j, err := svc.Ingest(context.Background(), req)
	require.NoError(t, err)
	return j
}

func TestIngestAssignsIncreasingNumbers(t *testing.T) {
	svc, st, _, fp := newService(t, 1<<20)
	require.NoError(t, svc.Init(context.Background()))
	for want := int64(1); want <= 3; want++ {
		assert.Equal(t, want, ingestOne(t, svc, job.IngestRequest{}).Number)
	}
	// Redémarrage du service sur le même store.
	svc2 := job.NewService(st, fp, events.NewBus(), 1<<20, time.Now)
	require.NoError(t, svc2.Init(context.Background()))
	assert.EqualValues(t, 4, ingestOne(t, svc2, job.IngestRequest{}).Number)
	got, err := st.GetJobByNumber(context.Background(), 4)
	require.NoError(t, err)
	assert.EqualValues(t, 4, got.Number)
}

func TestIngestUsesReservedNumber(t *testing.T) {
	svc, _, _, _ := newService(t, 1<<20)
	require.NoError(t, svc.Init(context.Background()))
	n, err := svc.ReserveNumber(context.Background())
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, n, ingestOne(t, svc, job.IngestRequest{Number: n}).Number)
	assert.EqualValues(t, 2, ingestOne(t, svc, job.IngestRequest{}).Number)
}

func TestIngestSeedsLazilyWithoutInit(t *testing.T) {
	svc, st, _, fp := newService(t, 1<<20)
	for i := 0; i < 3; i++ {
		ingestOne(t, svc, job.IngestRequest{})
	}
	svc2 := job.NewService(st, fp, events.NewBus(), 1<<20, time.Now)
	assert.EqualValues(t, 4, ingestOne(t, svc2, job.IngestRequest{}).Number)
}

func TestCancel(t *testing.T) {
	svc, _, bus, fp := newService(t, 1<<20)
	ctx := context.Background()
	fp.setFault("p", &printer.Fault{Type: printer.FaultPaused})
	held, err := svc.Ingest(ctx, job.IngestRequest{
		PrinterSlug: "p",
		Body:        strings.NewReader("a"),
		Fault:       &printer.Fault{Type: printer.FaultPaused},
	})
	require.NoError(t, err)
	done, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "q", Body: strings.NewReader("b")})
	require.NoError(t, err)

	ch, cancel := bus.Subscribe(8)
	defer cancel()
	require.NoError(t, svc.Cancel(ctx, held.ID))
	got, err := svc.Get(ctx, held.ID)
	require.NoError(t, err)
	assert.Equal(t, job.StatusCanceled, got.Status)
	assert.NotNil(t, got.CompletedAt)
	ev := <-ch
	assert.Equal(t, events.JobUpdated, ev.Type)

	assert.ErrorIs(t, svc.Cancel(ctx, held.ID), job.ErrNotCancelable)
	assert.ErrorIs(t, svc.Cancel(ctx, done.ID), job.ErrNotCancelable)

	byNum, err := svc.GetByNumber(ctx, done.Number)
	require.NoError(t, err)
	assert.Equal(t, done.ID, byNum.ID)
}

// brokenReader rend n octets puis échoue.
type brokenReader struct {
	data   []byte
	err    error
	onFail func()
}

func (b *brokenReader) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		if b.onFail != nil {
			b.onFail()
		}
		return 0, b.err
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func TestIngestIncompleteStream(t *testing.T) {
	svc, _, bus, _ := newService(t, 1<<20)
	ch, cancel := bus.Subscribe(8)
	defer cancel()
	ctx, stop := context.WithCancel(context.Background())
	// Client parti : le contexte de la requête est annulé au moment de l'erreur.
	body := &brokenReader{data: []byte("%PDF-1.7\nabc"), err: io.ErrUnexpectedEOF, onFail: stop}
	j, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Protocol: "ipp", Body: body})
	require.ErrorIs(t, err, job.ErrIncomplete)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NotEmpty(t, j.ID)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, int64(12), j.Size)
	assert.Contains(t, j.Reason, "12 octets")
	assert.Equal(t, printer.LangPDF, j.Language)
	assert.NotNil(t, j.CompletedAt)
	assert.Equal(t, events.JobCreated, (<-ch).Type)

	got, err := svc.Get(context.Background(), j.ID)
	require.NoError(t, err)
	assert.Equal(t, job.StatusRejected, got.Status)
	rc, err := svc.OpenRaw(j.ID)
	require.NoError(t, err)
	data, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, "%PDF-1.7\nabc", string(data))
}

// insertFailStore échoue à l'insertion (erreur de base).
type insertFailStore struct{ job.Store }

func (insertFailStore) InsertJob(context.Context, job.Job) error {
	return errors.New("base indisponible")
}

// writeFailStore simule une erreur de disque après écriture partielle.
type writeFailStore struct{ job.Store }

func (w writeFailStore) WriteRaw(id string, r io.Reader, max int64) (int64, bool, error) {
	n, _, _ := w.Store.WriteRaw(id, io.LimitReader(r, 2), max)
	return n, false, errors.New("disque plein")
}

func TestIngestStoreErrorRemovesBlob(t *testing.T) {
	for name, wrap := range map[string]func(job.Store) job.Store{
		"insert": func(s job.Store) job.Store { return insertFailStore{s} },
		"write":  func(s job.Store) job.Store { return writeFailStore{s} },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(dir)
			require.NoError(t, err)
			t.Cleanup(func() { _ = st.Close() })
			svc := job.NewService(wrap(st), &fakePrinters{}, events.NewBus(), 1<<20, time.Now)
			_, err = svc.Ingest(context.Background(), job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("abcdef")})
			require.Error(t, err)
			assert.NotErrorIs(t, err, job.ErrIncomplete)
			entries, err := os.ReadDir(filepath.Join(dir, "jobs"))
			if err == nil {
				assert.Empty(t, entries, "blob orphelin")
			}
		})
	}
}

func TestCancelReleaseRace(t *testing.T) {
	svc, _, bus, fp := newService(t, 1<<20)
	ctx := context.Background()
	fp.setFault("p", &printer.Fault{Type: printer.FaultPaused})
	ch, cancel := bus.Subscribe(1024)
	defer cancel()
	for range 30 {
		held, err := svc.Ingest(ctx, job.IngestRequest{
			PrinterSlug: "p",
			Body:        strings.NewReader("a"),
			Fault:       &printer.Fault{Type: printer.FaultPaused},
		})
		require.NoError(t, err)
		require.Equal(t, job.StatusHeld, held.Status)
		var wg sync.WaitGroup
		var cancelErr error
		wg.Add(2)
		go func() { defer wg.Done(); cancelErr = svc.Cancel(ctx, held.ID) }()
		go func() { defer wg.Done(); assert.NoError(t, svc.ReleaseHeld(ctx, "p")) }()
		wg.Wait()

		got, err := svc.Get(ctx, held.ID)
		require.NoError(t, err)
		if cancelErr == nil {
			assert.Equal(t, job.StatusCanceled, got.Status)
		} else {
			require.ErrorIs(t, cancelErr, job.ErrNotCancelable)
			assert.Equal(t, job.StatusCompleted, got.Status)
		}
		updates := 0
		for len(ch) > 0 {
			if ev := <-ch; ev.Type == events.JobUpdated && ev.Data.(job.Job).ID == held.ID {
				updates++
			}
		}
		assert.Equal(t, 1, updates)
	}
}

func TestIngestAbortedJobReason(t *testing.T) {
	svc, _, _, _ := newService(t, 1<<20)
	body := &brokenReader{data: []byte("abc"), err: &job.AbortError{Reason: "Travail abandonné : dernier document jamais reçu"}}
	j, err := svc.Ingest(context.Background(), job.IngestRequest{PrinterSlug: "p", Protocol: "ipp", Body: body})
	require.ErrorIs(t, err, job.ErrIncomplete)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, "Travail abandonné : dernier document jamais reçu après 3 octets", j.Reason)
}

// fakeRenderer déclare rendables les langages listés et note les mises en file.
type fakeRenderer struct {
	mu    sync.Mutex
	langs map[printer.Language]bool
	ids   []string
}

func (f *fakeRenderer) Renderable(l printer.Language) bool { return f.langs[l] }

func (f *fakeRenderer) Enqueue(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, id)
}

func TestIngestSetsRenderStatus(t *testing.T) {
	svc, st, _, _ := newService(t, 1<<20)
	ctx := context.Background()

	// Sans moteur de rendu : rien n'est rendable.
	j, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("^XA^XZ")})
	require.NoError(t, err)
	assert.False(t, j.Renderable)
	assert.Equal(t, job.RenderNone, j.RenderStatus)

	fr := &fakeRenderer{langs: map[printer.Language]bool{printer.LangZPL: true}}
	svc.SetRenderer(fr)
	zpl, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("^XA^XZ")})
	require.NoError(t, err)
	assert.True(t, zpl.Renderable)
	assert.Equal(t, job.RenderPending, zpl.RenderStatus)
	stored, err := st.GetJob(ctx, zpl.ID)
	require.NoError(t, err)
	assert.Equal(t, job.RenderPending, stored.RenderStatus)
	assert.True(t, stored.Renderable)

	txt, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("bonjour")})
	require.NoError(t, err)
	assert.False(t, txt.Renderable)
	assert.Equal(t, job.RenderNone, txt.RenderStatus)

	fr.mu.Lock()
	defer fr.mu.Unlock()
	assert.Equal(t, []string{zpl.ID}, fr.ids, "seul le travail rendable est mis en file")
}

func TestFinishRender(t *testing.T) {
	svc, st, bus, _ := newService(t, 1<<20)
	ctx := context.Background()
	svc.SetRenderer(&fakeRenderer{langs: map[printer.Language]bool{printer.LangText: true, printer.LangZPL: true}})
	ch, cancel := bus.Subscribe(16)
	defer cancel()

	txt, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("bonjour")})
	require.NoError(t, err)
	require.NoError(t, svc.FinishRender(ctx, txt.ID, 4, "", false))
	got, err := st.GetJob(ctx, txt.ID)
	require.NoError(t, err)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 4, got.Pages)
	assert.Equal(t, txt.Size, got.Size)
	assert.Equal(t, txt.Status, got.Status)

	var updated *job.Job
	for updated == nil {
		select {
		case e := <-ch:
			if e.Type == events.JobUpdated {
				j := e.Data.(job.Job)
				updated = &j
			}
		case <-time.After(2 * time.Second):
			t.Fatal("aucun job.updated")
		}
	}
	assert.Equal(t, txt.ID, updated.ID)
	assert.Equal(t, job.RenderDone, updated.RenderStatus)

	// Le compte de la détection ZPL fait foi.
	zpl, err := svc.Ingest(ctx, job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("^XA^XZ^XA^XZ")})
	require.NoError(t, err)
	require.Equal(t, 2, zpl.Pages)
	require.NoError(t, svc.FinishRender(ctx, zpl.ID, 5, "moteur en panne", true))
	got, err = st.GetJob(ctx, zpl.ID)
	require.NoError(t, err)
	assert.Equal(t, job.RenderFailed, got.RenderStatus)
	assert.Equal(t, "moteur en panne", got.RenderError)
	assert.Equal(t, 2, got.Pages)

	// Travail supprimé entre-temps : pas d'erreur, rien n'est recréé.
	require.NoError(t, svc.Delete(ctx, txt.ID))
	require.NoError(t, svc.FinishRender(ctx, txt.ID, 1, "", false))
	_, err = st.GetJob(ctx, txt.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
}

// miniPDF est un PDF sans xref (repli textuel) de n pages.
func miniPDF(n int) string {
	var sb strings.Builder
	sb.WriteString("%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	sb.WriteString("2 0 obj\n<< /Type /Pages /Kids [] /Count 9 >>\nendobj\n")
	for i := range n {
		sb.WriteString(strings.Replace("N 0 obj\n<< /Type /Page /Parent 2 0 R >>\nendobj\n", "N", string(rune('3'+i)), 1))
	}
	return sb.String()
}

func TestIngestPDFSetsPages(t *testing.T) {
	svc, _, _, _ := newService(t, 1<<20)
	j, err := svc.Ingest(context.Background(), job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader(miniPDF(3))})
	require.NoError(t, err)
	assert.Equal(t, printer.LangPDF, j.Language)
	assert.Equal(t, 3, j.Pages)
	assert.False(t, j.Renderable)
	assert.Equal(t, job.RenderNone, j.RenderStatus)

	// PDF illisible : Pages 0, le travail est quand même conservé.
	j, err = svc.Ingest(context.Background(), job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader("%PDF-1.4\nn'importe quoi")})
	require.NoError(t, err)
	assert.Equal(t, printer.LangPDF, j.Language)
	assert.Equal(t, 0, j.Pages)
}

func TestIngestTruncatedPDFCountsPartialBytes(t *testing.T) {
	body := miniPDF(3)
	svc, _, _, _ := newService(t, int64(strings.Index(body, "5 0 obj")))
	j, err := svc.Ingest(context.Background(), job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader(body)})
	require.NoError(t, err)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.True(t, j.Truncated)
	assert.Equal(t, 2, j.Pages)
}

// Une panique du compteur de pages PDF ne perd pas le travail (brut déjà
// écrit) et ne fait pas tomber le processus : Pages reste à 0.
func TestIngestPDFCounterPanicKeepsJob(t *testing.T) {
	restore := job.SetPDFPageCount(func(io.ReaderAt, int64) (int, error) {
		panic("compteur en panique")
	})
	t.Cleanup(restore)
	svc, st, _, _ := newService(t, 1<<20)
	body := miniPDF(2)

	var j job.Job
	require.NotPanics(t, func() {
		var err error
		j, err = svc.Ingest(context.Background(), job.IngestRequest{PrinterSlug: "p", Body: strings.NewReader(body)})
		require.NoError(t, err)
	})
	assert.Equal(t, printer.LangPDF, j.Language)
	assert.Equal(t, 0, j.Pages)
	assert.Equal(t, job.StatusCompleted, j.Status)
	got, err := svc.Get(context.Background(), j.ID)
	require.NoError(t, err)
	assert.Equal(t, j.ID, got.ID)
	rc, err := st.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, body, string(data))
}
