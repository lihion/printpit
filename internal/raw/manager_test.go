package raw_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/raw"
	"github.com/printpit/printpit/internal/store"
)

const testIdle = 200 * time.Millisecond

type env struct {
	printers *printer.Service
	jobs     *job.Service
	store    *store.Store
	mgr      *raw.Manager
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// newEnv démarre un gestionnaire sur de vrais services ; les imprimantes sont créées avant Run.
func newEnv(t *testing.T, ports map[string]int) *env {
	t.Helper()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	ps := printer.NewService(st, bus)
	require.NoError(t, ps.Load(context.Background()))
	for slug, port := range ports {
		p := printer.Presets()[1].Printer
		p.Slug, p.Name = slug, slug
		p.Raw = printer.RawConfig{Enabled: true, Port: port}
		_, err := ps.Create(context.Background(), p)
		require.NoError(t, err)
	}
	js := job.NewService(st, ps, bus, 1<<20, time.Now)
	mgr := raw.NewManager(ps, js, bus, testIdle, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = mgr.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("Run ne s'arrête pas")
		}
	})
	return &env{printers: ps, jobs: js, store: st, mgr: mgr}
}

func (e *env) waitListening(t *testing.T, slug string) {
	t.Helper()
	require.Eventually(t, func() bool { return e.mgr.Status(slug).Listening }, 2*time.Second, 10*time.Millisecond)
}

func (e *env) waitJobs(t *testing.T, n int) []job.Job {
	t.Helper()
	var jobs []job.Job
	require.Eventually(t, func() bool {
		var err error
		jobs, _, err = e.jobs.List(context.Background(), job.Filter{})
		return err == nil && len(jobs) >= n
	}, 2*time.Second, 20*time.Millisecond)
	return jobs
}

func (e *env) rawOf(t *testing.T, j job.Job) string {
	t.Helper()
	rc, err := e.store.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	b, err := io.ReadAll(rc)
	require.NoError(t, err)
	return string(b)
}

func dial(t *testing.T, port int) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestRawCapturesJob(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	_, err := c.Write([]byte("^XA^FDok^FS^XZ"))
	require.NoError(t, err)
	require.NoError(t, c.Close())

	jobs := e.waitJobs(t, 1)
	require.Len(t, jobs, 1)
	assert.Equal(t, "raw", jobs[0].Protocol)
	assert.Equal(t, "zebra", jobs[0].PrinterSlug)
	assert.Equal(t, "127.0.0.1", jobs[0].ClientAddr)
	assert.Equal(t, "^XA^FDok^FS^XZ", e.rawOf(t, jobs[0]))
	assert.Equal(t, job.StatusCompleted, jobs[0].Status, "fermeture par le client : fin normale")
}

func TestRawResetMidJobIsRejected(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	_, err := c.Write([]byte("^XA^FDcoupé"))
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond) // octets lus par le serveur avant le RST
	require.NoError(t, c.(*net.TCPConn).SetLinger(0))
	require.NoError(t, c.Close())

	jobs := e.waitJobs(t, 1)
	assert.Equal(t, job.StatusRejected, jobs[0].Status)
	assert.Contains(t, jobs[0].Reason, "Flux interrompu après 12 octets")
	assert.Equal(t, "^XA^FDcoupé", e.rawOf(t, jobs[0]))
}

func TestRawIdleTimeoutEndsJob(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	start := time.Now()
	_, err := c.Write([]byte("^XA^FDidle^FS^XZ"))
	require.NoError(t, err)

	jobs := e.waitJobs(t, 1)
	assert.Less(t, time.Since(start), time.Second)
	assert.Equal(t, "^XA^FDidle^FS^XZ", e.rawOf(t, jobs[0]))
	assert.Equal(t, job.StatusCompleted, jobs[0].Status, "délai d'inactivité : fin normale")

	// Le serveur a fermé la connexion : la lecture se termine par EOF.
	require.NoError(t, c.SetReadDeadline(time.Now().Add(time.Second)))
	_, err = c.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.EOF)
}

func TestRawConcurrentConnections(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	a, b := dial(t, port), dial(t, port)
	_, err := a.Write([]byte(strings.Repeat("A", 64<<10)))
	require.NoError(t, err)
	_, err = b.Write([]byte(strings.Repeat("B", 64<<10)))
	require.NoError(t, err)
	require.NoError(t, a.Close())
	require.NoError(t, b.Close())

	jobs := e.waitJobs(t, 2)
	require.Len(t, jobs, 2)
	seen := map[byte]bool{}
	for _, j := range jobs {
		body := e.rawOf(t, j)
		require.Len(t, body, 64<<10)
		assert.Equal(t, strings.Repeat(body[:1], 64<<10), body)
		seen[body[0]] = true
	}
	assert.Equal(t, map[byte]bool{'A': true, 'B': true}, seen)
}

func TestRawOfflineRefuses(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")
	ctx := context.Background()

	_, err := e.printers.SetFault(ctx, "zebra", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return false
		}
		return true
	}, 2*time.Second, 20*time.Millisecond)
	assert.False(t, e.mgr.Status("zebra").Listening)

	_, err = e.printers.ClearFault(ctx, "zebra")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}, 2*time.Second, 20*time.Millisecond)
}

func TestRawOfflineOnce(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	_, err := e.printers.SetFault(context.Background(), "zebra", printer.Fault{Type: printer.FaultOffline, Once: true})
	require.NoError(t, err)

	c1 := dial(t, port)
	_, _ = c1.Write([]byte("^XA^FDperdu^FS^XZ"))
	require.NoError(t, c1.SetReadDeadline(time.Now().Add(time.Second)))
	_, err = c1.Read(make([]byte, 1))
	require.Error(t, err) // RST ou EOF, jamais de donnée
	_ = c1.Close()

	require.Eventually(t, func() bool {
		p, _ := e.printers.Get("zebra")
		return p.Fault == nil
	}, 2*time.Second, 10*time.Millisecond)

	c2 := dial(t, port)
	_, err = c2.Write([]byte("^XA^FDok^FS^XZ"))
	require.NoError(t, err)
	require.NoError(t, c2.Close())

	jobs := e.waitJobs(t, 1)
	time.Sleep(300 * time.Millisecond)
	jobs = e.waitJobs(t, 1)
	require.Len(t, jobs, 1)
	assert.Equal(t, "^XA^FDok^FS^XZ", e.rawOf(t, jobs[0]))
}

func TestManagerPortBusyDoesNotStopOthers(t *testing.T) {
	busy := freePort(t)
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(busy))
	require.NoError(t, err)
	defer ln.Close()
	good := freePort(t)

	e := newEnv(t, map[string]int{"a": busy, "b": good})
	e.waitListening(t, "b")

	sa := e.mgr.Status("a")
	assert.False(t, sa.Listening)
	assert.NotEmpty(t, sa.Error)

	c := dial(t, good)
	_, err = c.Write([]byte("^XA^FDb^FS^XZ"))
	require.NoError(t, err)
	require.NoError(t, c.Close())
	jobs := e.waitJobs(t, 1)
	assert.Equal(t, "b", jobs[0].PrinterSlug)
}

func TestRawStatusOnlyIsNotJob(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	_, err := c.Write([]byte("~HS"))
	require.NoError(t, err)
	require.NoError(t, c.Close())

	require.Eventually(t, func() bool { return e.mgr.Status("zebra").StatusQueries == 1 }, 2*time.Second, 10*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	jobs, _, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

func TestRunShutdownWithChattyClient(t *testing.T) {
	port := freePort(t)
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	defer st.Close()
	bus := events.NewBus()
	ps := printer.NewService(st, bus)
	require.NoError(t, ps.Load(context.Background()))
	p := printer.Presets()[1].Printer
	p.Slug, p.Name = "zebra", "zebra"
	p.Raw = printer.RawConfig{Enabled: true, Port: port}
	_, err = ps.Create(context.Background(), p)
	require.NoError(t, err)
	js := job.NewService(st, ps, bus, 1<<20, time.Now)
	mgr := raw.NewManager(ps, js, bus, testIdle, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = mgr.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { return mgr.Status("zebra").Listening }, 2*time.Second, 10*time.Millisecond)

	c := dial(t, port)
	stop := make(chan struct{})
	defer close(stop)
	go func() { // un octet bien plus souvent que le délai d'inactivité
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				if _, err := c.Write([]byte("A")); err != nil {
					return
				}
			}
		}
	}()
	time.Sleep(400 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run ne rend pas la main avec un client bavard")
	}

	jobs, _, err := js.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	rc, err := st.OpenRaw(jobs[0].ID)
	require.NoError(t, err)
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	require.NotEmpty(t, b)
	assert.Equal(t, strings.Repeat("A", len(b)), string(b))
}

func TestRawRespondsToStatusQueries(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	_, err := c.Write([]byte("~HI"))
	require.NoError(t, err)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 128)
	n, err := c.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "\x02ZD421-203dpi,V84.20.18Z,8,8192KB\x03\r\n", string(buf[:n]))
}

func TestRawPersistentStatusPollingIsNotJob(t *testing.T) {
	// Seuils abaissés : sans reset du préfixe, 6 Kio de ~HS (> 2 Kio) deviendraient un travail.
	oldDecision, oldMax := raw.DecisionSize(), raw.MaxStatusBuffer()
	raw.SetThresholds(1024, 2048)
	t.Cleanup(func() { raw.SetThresholds(oldDecision, oldMax) })

	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	const polls = 2000
	go func() {
		for range polls {
			if _, err := c.Write([]byte("~HS")); err != nil {
				return
			}
		}
	}()
	// Chaque requête produit 3 lignes de réponse : on les lit toutes.
	want := polls * len("\x02030,0,0,1218,000,0,0,0,000,0,0,0\x03\r\n\x02000,0,0,0,0,2,6,0,00000000,1,000\x03\r\n\x021234,0\x03\r\n")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAtLeast(c, make([]byte, want), want)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	require.NoError(t, c.Close())

	require.Eventually(t, func() bool { return e.mgr.Status("zebra").StatusQueries == 1 }, 2*time.Second, 10*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	jobs, _, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

func TestRawStatusThenLabelKeepsLabel(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	_, err := c.Write([]byte("~HS"))
	require.NoError(t, err)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = io.ReadAtLeast(c, make([]byte, 10), 10)
	require.NoError(t, err)
	_, err = c.Write([]byte("^XA^FDok^FS^XZ"))
	require.NoError(t, err)
	require.NoError(t, c.Close())

	jobs := e.waitJobs(t, 1)
	require.Len(t, jobs, 1)
	assert.Contains(t, e.rawOf(t, jobs[0]), "^XA^FDok^FS^XZ")
}

func TestRawStatusReflectsLiveFault(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")

	c := dial(t, port)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 256)
	_, err := c.Write([]byte("~HS"))
	require.NoError(t, err)
	n, err := c.Read(buf)
	require.NoError(t, err)
	assert.Contains(t, string(buf[:n]), "\x02030,0,0,")

	_, err = e.printers.SetFault(context.Background(), "zebra", printer.Fault{Type: printer.FaultMediaEmpty})
	require.NoError(t, err)
	_, err = c.Write([]byte("~HS"))
	require.NoError(t, err)
	n, err = c.Read(buf)
	require.NoError(t, err)
	assert.Contains(t, string(buf[:n]), "\x02030,1,0,")
}

func TestRawReceiptStatusThenTextKeepsLF(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")
	p := printer.Presets()[3].Printer
	p.Slug, p.Name = "zebra", "zebra"
	p.Raw = printer.RawConfig{Enabled: true, Port: port}
	_, err := e.printers.Update(context.Background(), "zebra", p)
	require.NoError(t, err)

	c := dial(t, port)
	_, err = c.Write([]byte("\x10\x04\x01\n"))
	require.NoError(t, err)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = io.ReadAtLeast(c, make([]byte, 1), 1)
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	_, err = c.Write([]byte("Bonjour\n"))
	require.NoError(t, err)
	require.NoError(t, c.Close())

	jobs := e.waitJobs(t, 1)
	assert.Contains(t, e.rawOf(t, jobs[0]), "\nBonjour\n")
}

// http-500 est sans objet en Raw : le travail est capturé et la panne n'est pas consommée.
func TestRawHTTP500IsIgnored(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")
	_, err := e.printers.SetFault(context.Background(), "zebra", printer.Fault{Type: printer.FaultHTTP500, Once: true})
	require.NoError(t, err)

	c := dial(t, port)
	_, err = c.Write([]byte("^XA^FDok^FS^XZ"))
	require.NoError(t, err)
	require.NoError(t, c.Close())

	jobs := e.waitJobs(t, 1)
	assert.Equal(t, job.StatusCompleted, jobs[0].Status)
	p, _ := e.printers.Get("zebra")
	require.NotNil(t, p.Fault)
	assert.Equal(t, printer.FaultHTTP500, p.Fault.Type)
}

// slow « once » : une connexion d'état seule est retardée mais ne consomme pas la panne ;
// la connexion portant un travail la consomme.
func TestRawSlowOnceNotConsumedByStatusOnly(t *testing.T) {
	port := freePort(t)
	e := newEnv(t, map[string]int{"zebra": port})
	e.waitListening(t, "zebra")
	_, err := e.printers.SetFault(context.Background(), "zebra", printer.Fault{Type: printer.FaultSlow, Once: true, DelayMS: 50})
	require.NoError(t, err)

	c := dial(t, port)
	_, err = c.Write([]byte("~HS"))
	require.NoError(t, err)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = io.ReadAtLeast(c, make([]byte, 10), 10)
	require.NoError(t, err)
	require.NoError(t, c.Close())
	require.Eventually(t, func() bool { return e.mgr.Status("zebra").StatusQueries == 1 }, 2*time.Second, 10*time.Millisecond)
	p, _ := e.printers.Get("zebra")
	require.NotNil(t, p.Fault, "la panne ne doit pas être consommée par une connexion d'état")

	c2 := dial(t, port)
	_, err = c2.Write([]byte("^XA^FDok^FS^XZ"))
	require.NoError(t, err)
	require.NoError(t, c2.Close())
	e.waitJobs(t, 1)
	require.Eventually(t, func() bool {
		p, _ := e.printers.Get("zebra")
		return p.Fault == nil
	}, 2*time.Second, 10*time.Millisecond)
}

// À l'arrêt, les octets déjà reçus par le noyau mais pas encore lus sont capturés.
func TestRawShutdownDrainsBufferedBytes(t *testing.T) {
	port := freePort(t)
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	ps := printer.NewService(st, bus)
	require.NoError(t, ps.Load(context.Background()))
	p := printer.Presets()[1].Printer
	p.Slug, p.Name = "zebra", "zebra"
	p.Raw = printer.RawConfig{Enabled: true, Port: port}
	_, err = ps.Create(context.Background(), p)
	require.NoError(t, err)
	// Le retard à l'acceptation garde le gestionnaire hors de Read pendant que les octets arrivent.
	_, err = ps.SetFault(context.Background(), "zebra", printer.Fault{Type: printer.FaultSlow, DelayMS: 5000})
	require.NoError(t, err)
	js := job.NewService(st, ps, bus, 1<<20, time.Now)
	mgr := raw.NewManager(ps, js, bus, testIdle, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = mgr.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { return mgr.Status("zebra").Listening }, 2*time.Second, 10*time.Millisecond)

	c := dial(t, port)
	_, err = c.Write([]byte("^XA^FDtampon^FS^XZ"))
	require.NoError(t, err)
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run ne s'arrête pas")
	}

	jobs, _, err := js.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	rc, err := st.OpenRaw(jobs[0].ID)
	require.NoError(t, err)
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	assert.Equal(t, "^XA^FDtampon^FS^XZ", string(b))
}
