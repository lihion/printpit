package job_test

import (
	"context"
	"io"
	"strings"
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
	cleared func(string)
}

func (f *fakePrinters) Get(slug string) (printer.Printer, bool) {
	return printer.Printer{Slug: slug}, true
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
	fp.cleared("p")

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
	svc, _, _, _ := newService(t, 1<<20)
	for ft, reason := range cases {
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
