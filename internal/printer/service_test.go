package printer_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
	"github.com/stretchr/testify/require"
)

func newSvc(t *testing.T) (*printer.Service, *store.Store, *events.Bus) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	svc := printer.NewService(st, bus)
	require.NoError(t, svc.Load(context.Background()))
	return svc, st, bus
}

func mk(slug string, port int) printer.Printer {
	p := printer.Presets()[1].Printer
	p.Slug = slug
	p.Name = slug
	p.Raw = printer.RawConfig{Enabled: true, Port: port}
	return p
}

func TestCreateRejectsDuplicateRawPort(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)

	_, err = svc.Create(ctx, mk("b", 9100))
	require.ErrorIs(t, err, printer.ErrConflict)
	require.ErrorContains(t, err, "9100")

	b := mk("b", 9100)
	b.Raw.Enabled = false
	got, err := svc.Create(ctx, b)
	require.NoError(t, err)
	require.Equal(t, printer.OriginUI, got.Origin)
	require.NotEmpty(t, got.UUID)
}

func TestCreateDuplicateSlug(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.Create(ctx, mk("a", 9101))
	require.ErrorIs(t, err, printer.ErrConflict)
}

func TestUpdateDeleteUI(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newSvc(t)
	created, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)

	upd := mk("ignored", 9102)
	upd.Name = "Renommée"
	got, err := svc.Update(ctx, "a", upd)
	require.NoError(t, err)
	require.Equal(t, "a", got.Slug)
	require.Equal(t, created.UUID, got.UUID)
	require.NotNil(t, got.Fault)
	require.Equal(t, 9102, got.Raw.Port)

	require.NoError(t, svc.Delete(ctx, "a"))
	_, err = st.GetPrinter(ctx, "a")
	require.ErrorIs(t, err, printer.ErrNotFound)
	require.ErrorIs(t, svc.Delete(ctx, "a"), printer.ErrNotFound)
}

func TestConfigPrintersAreReadOnly(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	require.NoError(t, svc.Sync(ctx, []printer.Printer{mk("c", 9100)}))

	_, err := svc.Update(ctx, "c", mk("c", 9100))
	require.ErrorIs(t, err, printer.ErrReadOnly)
	require.ErrorIs(t, svc.Delete(ctx, "c"), printer.ErrReadOnly)
	_, err = svc.SetFault(ctx, "c", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
}

func TestSyncOverridesAndKeepsUUID(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("zebra-1", 9100))
	require.NoError(t, err)
	_, err = svc.Create(ctx, mk("ui-only", 9200))
	require.NoError(t, err)

	require.NoError(t, svc.Sync(ctx, []printer.Printer{mk("zebra-1", 9100), mk("gone", 9300)}))
	p, ok := svc.Get("zebra-1")
	require.True(t, ok)
	require.Equal(t, printer.OriginConfig, p.Origin)
	require.Equal(t, printer.ConfigUUID("zebra-1"), p.UUID)

	_, err = svc.SetFault(ctx, "zebra-1", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	require.NoError(t, svc.Sync(ctx, []printer.Printer{mk("zebra-1", 9100), mk("gone", 9300)}))
	p, _ = svc.Get("zebra-1")
	require.Equal(t, printer.ConfigUUID("zebra-1"), p.UUID)
	require.NotNil(t, p.Fault, "la panne doit survivre à la synchronisation")

	require.NoError(t, svc.Sync(ctx, []printer.Printer{mk("zebra-1", 9100)}))
	_, ok = svc.Get("gone")
	require.False(t, ok)
	_, ok = svc.Get("ui-only")
	require.True(t, ok)
}

func TestSyncRejectsPortConflictWithUIPrinter(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("ui", 9100))
	require.NoError(t, err)
	err = svc.Sync(ctx, []printer.Printer{mk("cfg", 9100)})
	require.ErrorIs(t, err, printer.ErrConflict)
	_, ok := svc.Get("cfg")
	require.False(t, ok)
}

func TestConsumeFaultOnce(t *testing.T) {
	ctx := context.Background()
	svc, st, bus := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultReject, Once: true})
	require.NoError(t, err)

	ch, cancel := bus.Subscribe(8)
	defer cancel()

	f := svc.ConsumeFault("a")
	require.NotNil(t, f)
	require.Equal(t, printer.FaultReject, f.Type)
	require.Nil(t, svc.ConsumeFault("a"))

	stored, err := st.GetPrinter(ctx, "a")
	require.NoError(t, err)
	require.Nil(t, stored.Fault)
	ev := <-ch
	require.Equal(t, events.PrinterUpdated, ev.Type)
}

func TestConsumeFaultOnceConcurrent(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultReject, Once: true})
	require.NoError(t, err)

	var got atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if svc.ConsumeFault("a") != nil {
				got.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, got.Load())
}

func TestConsumeFaultPersistent(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	require.NotNil(t, svc.ConsumeFault("a"))
	require.NotNil(t, svc.ConsumeFault("a"))
}

func TestClearFaultNotifies(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultPaused})
	require.NoError(t, err)

	var got string
	svc.OnFaultCleared(func(slug string) { got = slug })
	p, err := svc.ClearFault(ctx, "a")
	require.NoError(t, err)
	require.Nil(t, p.Fault)
	require.Equal(t, "a", got)
}

type failingRepo struct {
	printer.Repository
	fail atomic.Bool
}

func (r *failingRepo) SavePrinter(ctx context.Context, p printer.Printer) error {
	if r.fail.Load() {
		return errors.New("disque plein")
	}
	return r.Repository.SavePrinter(ctx, p)
}

func TestConsumeFaultFailClosedOnSaveError(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	repo := &failingRepo{Repository: st}
	svc := printer.NewService(repo, events.NewBus())
	_, err = svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultReject, Once: true})
	require.NoError(t, err)

	repo.fail.Store(true)
	f := svc.ConsumeFault("a")
	require.NotNil(t, f)
	require.Equal(t, printer.FaultReject, f.Type)
	require.Nil(t, svc.ConsumeFault("a"))
}

func TestOnceRejectedForHoldingFaults(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	for _, ft := range []printer.FaultType{printer.FaultMediaEmpty, printer.FaultDoorOpen, printer.FaultPaused} {
		p := mk("x", 9100)
		p.Fault = &printer.Fault{Type: ft, Once: true}
		_, err := svc.Create(ctx, p)
		require.ErrorContains(t, err, "fault.once")
	}
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultPaused, Once: true})
	require.ErrorContains(t, err, "fault.once")
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultPaused})
	require.NoError(t, err)
	require.NotNil(t, svc.ConsumeFault("a"))
	require.NotNil(t, svc.ConsumeFault("a"))
}

// Le remplacement d'une panne retenante par une panne non retenante libère les
// travaux retenus ; le remplacement par une autre panne retenante ne les libère pas.
func TestSetFaultReplacementReleasesHeld(t *testing.T) {
	cases := []struct {
		name     string
		next     printer.Fault
		released bool
	}{
		{"reject once", printer.Fault{Type: printer.FaultReject, Once: true}, true},
		{"slow permanent", printer.Fault{Type: printer.FaultSlow, DelayMS: 10}, true},
		{"retenante vers retenante", printer.Fault{Type: printer.FaultMediaEmpty}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, _, _ := newSvc(t)
			_, err := svc.Create(ctx, mk("a", 9100))
			require.NoError(t, err)
			_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultPaused})
			require.NoError(t, err)

			var calls atomic.Int32
			svc.OnFaultCleared(func(string) { calls.Add(1) })
			_, err = svc.SetFault(ctx, "a", tc.next)
			require.NoError(t, err)
			if tc.released {
				require.EqualValues(t, 1, calls.Load())
			} else {
				require.EqualValues(t, 0, calls.Load())
			}
			// La consommation ultérieure d'une panne once ne déclenche pas de seconde libération.
			svc.ConsumeFault("a")
			require.EqualValues(t, map[bool]int32{true: 1, false: 0}[tc.released], calls.Load())
		})
	}
}

// Une panne non retenante remplacée par une autre ne libère rien.
func TestSetFaultNonHoldingReplacementDoesNotRelease(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newSvc(t)
	_, err := svc.Create(ctx, mk("a", 9100))
	require.NoError(t, err)
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	var calls atomic.Int32
	svc.OnFaultCleared(func(string) { calls.Add(1) })
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultReject})
	require.NoError(t, err)
	require.EqualValues(t, 0, calls.Load())
}
