package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
	"github.com/stretchr/testify/require"
)

type regCall struct {
	instance, service string
	port              int
	txt               []string
	down              bool
}

type fakeReg struct {
	mu    sync.Mutex
	calls []*regCall
	fail  error
}

type fakeHandle struct {
	r *fakeReg
	c *regCall
}

func (h fakeHandle) Shutdown() {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	h.c.down = true
}

func (r *fakeReg) Register(instance, service string, port int, txt []string) (Handle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return nil, r.fail
	}
	c := &regCall{instance: instance, service: service, port: port, txt: txt}
	r.calls = append(r.calls, c)
	return fakeHandle{r, c}, nil
}

// active retourne « instance|service|port » des annonces non retirées, triées.
func (r *fakeReg) active() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.calls {
		if !c.down {
			out = append(out, fmt.Sprintf("%s|%s|%d", c.instance, c.service, c.port))
		}
	}
	slices.Sort(out)
	return out
}

func (r *fakeReg) total() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func setup(t *testing.T, ports Ports) (*Advertiser, *printer.Service, *fakeReg) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	svc := printer.NewService(st, bus)
	require.NoError(t, svc.Load(context.Background()))
	reg := &fakeReg{}
	a := NewAdvertiser(svc, bus, reg, ports, "http://hote:8631", slog.New(slog.DiscardHandler))
	return a, svc, reg
}

func mkPrinter(slug, name string, rawPort int) printer.Printer {
	p := officeA4()
	p.Slug, p.Name, p.UUID = slug, name, ""
	p.Raw = printer.RawConfig{Enabled: true, Port: rawPort}
	return p
}

func TestAdvertiserRegistersServices(t *testing.T) {
	a, svc, reg := setup(t, Ports{IPP: 631})
	_, err := svc.Create(context.Background(), mkPrinter("office-a4", "Bureau", 9100))
	require.NoError(t, err)

	a.reconcile()
	require.Equal(t, []string{
		"Bureau|_ipp._tcp,_universal,_print|631",
		"Bureau|_ipps._tcp,_universal,_print|631",
		"Bureau|_pdl-datastream._tcp|9100",
	}, reg.active())
	for _, c := range reg.calls {
		if c.service == "_ipps._tcp,_universal,_print" {
			require.Contains(t, c.txt, "TLS=1.2")
		}
	}

	// Une réconciliation sans changement ne réannonce rien.
	a.reconcile()
	require.Equal(t, 3, reg.total())
}

func TestAdvertiserWithdrawsOnDisable(t *testing.T) {
	ctx := context.Background()
	a, svc, reg := setup(t, Ports{IPP: 631})
	p, err := svc.Create(ctx, mkPrinter("a", "A", 9100))
	require.NoError(t, err)
	a.reconcile()
	require.Len(t, reg.active(), 3)

	p.MDNS = false
	_, err = svc.Update(ctx, "a", p)
	require.NoError(t, err)
	a.reconcile()
	require.Empty(t, reg.active())

	p.MDNS = true
	_, err = svc.Update(ctx, "a", p)
	require.NoError(t, err)
	a.reconcile()
	require.Len(t, reg.active(), 3)

	// Panne offline permanente : retrait ; levée : réannonce.
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	a.reconcile()
	require.Empty(t, reg.active())
	_, err = svc.ClearFault(ctx, "a")
	require.NoError(t, err)
	a.reconcile()
	require.Len(t, reg.active(), 3)

	// offline « une fois » : l'annonce reste.
	_, err = svc.SetFault(ctx, "a", printer.Fault{Type: printer.FaultOffline, Once: true})
	require.NoError(t, err)
	a.reconcile()
	require.Len(t, reg.active(), 3)
}

func TestAdvertiserIPPDisabledOrNoPort(t *testing.T) {
	a, svc, reg := setup(t, Ports{})
	_, err := svc.Create(context.Background(), mkPrinter("a", "A", 9100))
	require.NoError(t, err)
	a.reconcile()
	require.Equal(t, []string{"A|_pdl-datastream._tcp|9100"}, reg.active())
}

func TestAdvertiserLPD(t *testing.T) {
	a, svc, reg := setup(t, Ports{LPD: 515})
	p := mkPrinter("a", "A", 9100)
	p.LPD.Enabled = true
	_, err := svc.Create(context.Background(), p)
	require.NoError(t, err)
	a.reconcile()
	require.Contains(t, reg.active(), "A|_printer._tcp|515")
	for _, c := range reg.calls {
		if c.service == "_printer._tcp" {
			require.Equal(t, []string{"rp=a"}, c.txt)
		}
	}
}

func TestAdvertiserRenames(t *testing.T) {
	ctx := context.Background()
	a, svc, reg := setup(t, Ports{IPP: 631})
	p, err := svc.Create(ctx, mkPrinter("a", "Ancien", 9100))
	require.NoError(t, err)
	a.reconcile()

	p.Name = "Nouveau"
	_, err = svc.Update(ctx, "a", p)
	require.NoError(t, err)
	a.reconcile()
	require.Equal(t, []string{
		"Nouveau|_ipp._tcp,_universal,_print|631",
		"Nouveau|_ipps._tcp,_universal,_print|631",
		"Nouveau|_pdl-datastream._tcp|9100",
	}, reg.active())
	require.Equal(t, 6, reg.total())
}

func TestAdvertiserRetractsDeleted(t *testing.T) {
	ctx := context.Background()
	a, svc, reg := setup(t, Ports{IPP: 631})
	_, err := svc.Create(ctx, mkPrinter("a", "A", 9100))
	require.NoError(t, err)
	a.reconcile()
	require.NoError(t, svc.Delete(ctx, "a"))
	a.reconcile()
	require.Empty(t, reg.active())
}

func TestDuplicateNames(t *testing.T) {
	ctx := context.Background()
	a, svc, reg := setup(t, Ports{})
	for i, slug := range []string{"c", "a", "b"} {
		_, err := svc.Create(ctx, mkPrinter(slug, "Même nom", 9100+i))
		require.NoError(t, err)
	}
	a.reconcile()
	require.Equal(t, []string{
		"Même nom (2)|_pdl-datastream._tcp|9102",
		"Même nom (3)|_pdl-datastream._tcp|9100",
		"Même nom|_pdl-datastream._tcp|9101",
	}, reg.active())
}

func TestAdvertiserRetriesAfterFailure(t *testing.T) {
	var gotListening bool
	var gotErr string
	a, svc, reg := setup(t, Ports{})
	a.OnStatus = func(l bool, e string) { gotListening, gotErr = l, e }
	_, err := svc.Create(context.Background(), mkPrinter("a", "A", 9100))
	require.NoError(t, err)

	reg.fail = errors.New("boum")
	a.reconcile()
	require.Empty(t, reg.active())
	require.Contains(t, gotErr, "boum")

	reg.fail = nil
	a.reconcile()
	require.Len(t, reg.active(), 1)
	require.True(t, gotListening)
	require.Empty(t, gotErr)
}

func TestAdvertiserRunShutsDownOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a, svc, reg := setup(t, Ports{})
	_, err := svc.Create(context.Background(), mkPrinter("a", "A", 9100))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	require.Eventually(t, func() bool { return len(reg.active()) == 1 }, 2*time.Second, 5*time.Millisecond)

	// Un événement printer.* déclenche la réconciliation.
	p, _ := svc.Get("a")
	p.Name = "B"
	_, err = svc.Update(context.Background(), "a", p)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return slices.Equal(reg.active(), []string{"B|_pdl-datastream._tcp|9100"}) }, 2*time.Second, 5*time.Millisecond)

	cancel()
	require.NoError(t, <-done)
	require.Empty(t, reg.active())
}

// statusReg est un faux Registrar qui expose l'état de son socket.
type statusReg struct {
	fakeReg
	listening bool
	err       string
}

func (r *statusReg) Status() (bool, string) { return r.listening, r.err }

func TestAdvertiserStatusFollowsSocket(t *testing.T) {
	a, _, _ := setup(t, Ports{})
	reg := &statusReg{}
	a.reg = reg
	var gotListening bool
	var gotErr string
	a.OnStatus = func(l bool, e string) { gotListening, gotErr = l, e }

	a.reconcile() // rien à annoncer : socket jamais ouvert
	require.False(t, gotListening)
	require.Empty(t, gotErr)

	reg.listening = true
	a.reconcile()
	require.True(t, gotListening)

	reg.listening, reg.err = false, "lecture mDNS : boum"
	a.reconcile()
	require.False(t, gotListening)
	require.Equal(t, "lecture mDNS : boum", gotErr)
}
