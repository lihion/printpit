package lpd

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net"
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

// syncBuffer est un tampon de journal sûr en concurrence.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	addr     string
	printers *printer.Service
	jobs     *job.Service
	dataDir  string
	logs     *syncBuffer
	stop     func() // arrête le serveur et attend la fin des connexions
}

func newEnv(t *testing.T, maxSize int64) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	printers := printer.NewService(st, bus)
	require.NoError(t, printers.Load(ctx))
	var p printer.Printer
	for _, pr := range printer.Presets() {
		if pr.ID == "office-a4" {
			p = pr.Printer
		}
	}
	p.Slug = "bureau"
	p.UUID = printer.ConfigUUID("bureau")
	p.Raw.Enabled = false
	p.LPD.Enabled = true
	_, err = printers.Create(ctx, p)
	require.NoError(t, err)
	q := p
	q.Slug, q.UUID, q.LPD.Enabled = "sans-lpd", printer.ConfigUUID("sans-lpd"), false
	_, err = printers.Create(ctx, q)
	require.NoError(t, err)

	jobs := job.NewService(st, printers, bus, maxSize, time.Now)
	require.NoError(t, jobs.Init(ctx))
	logs := &syncBuffer{}
	dataDir := t.TempDir()
	srv := NewServer(printers, jobs, dataDir, maxSize, 2*time.Second, slog.New(slog.NewTextHandler(logs, nil)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = srv.Serve(sctx, ln); close(done) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	return &env{addr: ln.Addr().String(), printers: printers, jobs: jobs, dataDir: dataDir, logs: logs, stop: stop}
}

// client LPD minimal.
type client struct {
	t *testing.T
	c net.Conn
}

func (e *env) dial(t *testing.T) *client {
	t.Helper()
	c, err := net.DialTimeout("tcp", e.addr, 2*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return &client{t: t, c: c}
}

func (c *client) send(s string) {
	c.t.Helper()
	_ = c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := io.WriteString(c.c, s)
	require.NoError(c.t, err)
}

func (c *client) reply() byte {
	c.t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 1)
	_, err := io.ReadFull(c.c, b)
	require.NoError(c.t, err)
	return b[0]
}

// file envoie un sous-fichier (0x02 contrôle, 0x03 données) et retourne la réponse finale.
func (c *client) file(sub byte, name string, data []byte) byte {
	c.t.Helper()
	c.send(fmt.Sprintf("%c%d %s\n", sub, len(data), name))
	require.Equal(c.t, byte(0), c.reply())
	c.send(string(data))
	c.send("\x00")
	return c.reply()
}

func (c *client) receiveJob(queue string) {
	c.t.Helper()
	c.send("\x02" + queue + "\n")
	require.Equal(c.t, byte(0), c.reply())
}

const control = "Hclient.example\nPalice\nJrapport\nNrapport.txt\nldfA001client\n"

func waitJobs(t *testing.T, e *env, n int) []job.Job {
	t.Helper()
	var js []job.Job
	require.Eventually(t, func() bool {
		var err error
		js, _, err = e.jobs.List(context.Background(), job.Filter{})
		return err == nil && len(js) == n
	}, 5*time.Second, 20*time.Millisecond)
	return js
}

func TestLPDReceiveJob(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	assert.Equal(t, byte(0), c.file(0x02, "cfA001client", []byte(control)))
	assert.Equal(t, byte(0), c.file(0x03, "dfA001client", []byte("bonjour LPD")))

	js := waitJobs(t, e, 1)
	assert.Equal(t, "lpd", js[0].Protocol)
	assert.Equal(t, "bureau", js[0].PrinterSlug)
	assert.Equal(t, "rapport", js[0].Attributes["job-name"])
	assert.Equal(t, "alice", js[0].Attributes["requesting-user-name"])
	assert.Equal(t, "client.example", js[0].Attributes["host"])
	assert.Equal(t, "rapport.txt", js[0].Attributes["document-name"])
	assert.Equal(t, "l", js[0].Attributes["lpd-format"])
	rc, err := e.jobs.OpenRaw(js[0].ID)
	require.NoError(t, err)
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	assert.Equal(t, "bonjour LPD", string(got))
	entries, _ := os.ReadDir(filepath.Join(e.dataDir, "tmp"))
	assert.Empty(t, entries, "fichier temporaire supprimé")
}

func TestLPDDataBeforeControl(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	assert.Equal(t, byte(0), c.file(0x03, "dfA001client", []byte("données d'abord")))
	time.Sleep(100 * time.Millisecond)
	js, _, _ := e.jobs.List(context.Background(), job.Filter{})
	assert.Empty(t, js, "pas d'ingestion avant le fichier de contrôle")
	assert.Equal(t, byte(0), c.file(0x02, "cfA001client", []byte(control)))

	js = waitJobs(t, e, 1)
	assert.Equal(t, "alice", js[0].Attributes["requesting-user-name"])
	assert.EqualValues(t, len("données d'abord"), js[0].Size)
}

func TestLPDUnknownQueue(t *testing.T) {
	e := newEnv(t, 64<<20)
	for _, q := range []string{"inconnue", "sans-lpd"} {
		c := e.dial(t)
		c.send("\x02" + q + "\n")
		assert.Equal(t, byte(1), c.reply(), q)
		_ = c.c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err := c.c.Read(make([]byte, 1))
		assert.Error(t, err, "connexion fermée")
	}
}

func TestLPDQueueState(t *testing.T) {
	e := newEnv(t, 64<<20)
	ctx := context.Background()
	state := func(cmd byte) string {
		c := e.dial(t)
		c.send(fmt.Sprintf("%cbureau\n", cmd))
		_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
		b, _ := io.ReadAll(c.c)
		return string(b)
	}
	name := func() string { p, _ := e.printers.Get("bureau"); return p.Name }()
	assert.Equal(t, name+" is ready and printing\n", state(0x03))

	_, err := e.printers.SetFault(ctx, "bureau", printer.Fault{Type: printer.FaultPaused})
	require.NoError(t, err)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	assert.Equal(t, byte(0), c.file(0x03, "dfA1", []byte("x")))
	waitJobs(t, e, 1)
	out := state(0x04)
	assert.True(t, strings.HasPrefix(out, name+" is ready and printing\n"), out)
	assert.Contains(t, out, "held 1 alice")

	_, err = e.printers.SetFault(ctx, "bureau", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	// offline : la connexion est coupée avant toute réponse d'état.
	c = e.dial(t)
	c.send("\x03bureau\n")
	_ = c.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = c.c.Read(make([]byte, 1))
	assert.Error(t, err)

	// \x05 et \x01 : ACK.
	_, err = e.printers.ClearFault(ctx, "bureau")
	require.NoError(t, err)
	for _, cmd := range []byte{0x05, 0x01} {
		c = e.dial(t)
		c.send(fmt.Sprintf("%cbureau\n", cmd))
		assert.Equal(t, byte(0), c.reply())
	}
}

func TestLPDFaultReject(t *testing.T) {
	e := newEnv(t, 64<<20)
	_, err := e.printers.SetFault(context.Background(), "bureau", printer.Fault{Type: printer.FaultReject})
	require.NoError(t, err)
	c := e.dial(t)
	c.receiveJob("bureau")
	assert.Equal(t, byte(0), c.file(0x02, "cfA1", []byte(control)))
	assert.Equal(t, byte(1), c.file(0x03, "dfA1", []byte("refusé")))
	js := waitJobs(t, e, 1)
	assert.Equal(t, job.StatusRejected, js[0].Status)
}

func TestLPDFaultSlow(t *testing.T) {
	e := newEnv(t, 64<<20)
	_, err := e.printers.SetFault(context.Background(), "bureau", printer.Fault{Type: printer.FaultSlow, DelayMS: 300})
	require.NoError(t, err)
	c := e.dial(t)
	start := time.Now()
	c.send("\x02bureau\n")
	assert.Equal(t, byte(0), c.reply())
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
}

func TestLPDFaultHeld(t *testing.T) {
	e := newEnv(t, 64<<20)
	_, err := e.printers.SetFault(context.Background(), "bureau", printer.Fault{Type: printer.FaultMediaEmpty})
	require.NoError(t, err)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	assert.Equal(t, byte(0), c.file(0x03, "dfA1", []byte("retenu")))
	js := waitJobs(t, e, 1)
	assert.Equal(t, job.StatusHeld, js[0].Status)
}

func TestLPDFaultOffline(t *testing.T) {
	e := newEnv(t, 64<<20)
	_, err := e.printers.SetFault(context.Background(), "bureau", printer.Fault{Type: printer.FaultOffline})
	require.NoError(t, err)
	c := e.dial(t)
	c.send("\x02bureau\n")
	_ = c.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = c.c.Read(make([]byte, 1))
	assert.Error(t, err)
}

func TestLPDLargeData(t *testing.T) {
	e := newEnv(t, 64<<20)
	data := make([]byte, 5<<20)
	_, _ = rand.Read(data)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	assert.Equal(t, byte(0), c.file(0x03, "dfA1", data))
	js := waitJobs(t, e, 1)
	rc, err := e.jobs.OpenRaw(js[0].ID)
	require.NoError(t, err)
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	assert.True(t, bytes.Equal(data, got), "octets identiques")
}

func TestLPDStreamUntilEOF(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	c.send("\x030 dfA1\n")
	require.Equal(t, byte(0), c.reply())
	c.send("flux sans taille")
	require.NoError(t, c.c.(*net.TCPConn).CloseWrite())
	js := waitJobs(t, e, 1)
	assert.EqualValues(t, len("flux sans taille"), js[0].Size)
}

func TestLPDAnnouncedTooLarge(t *testing.T) {
	e := newEnv(t, 1000)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	c.send("\x032000 dfA1\n")
	assert.Equal(t, byte(1), c.reply())
	js, _, _ := e.jobs.List(context.Background(), job.Filter{})
	assert.Empty(t, js)
}

func TestLPDStreamTooLarge(t *testing.T) {
	e := newEnv(t, 1000)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	c.send("\x030 dfA1\n")
	require.Equal(t, byte(0), c.reply())
	c.send(strings.Repeat("a", 5000))
	assert.Equal(t, byte(1), c.reply())
	js := waitJobs(t, e, 1)
	assert.Equal(t, job.StatusRejected, js[0].Status)
	assert.True(t, js[0].Truncated)
}

func TestLPDDisconnectMidJob(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	c.send("\x03100 dfA1\n")
	require.Equal(t, byte(0), c.reply())
	c.send("seulement un début")
	_ = c.c.Close()

	// Aucun octet perdu : le partiel est enregistré rejeté, avec les attributs du contrôle.
	js := waitJobs(t, e, 1)
	assert.Equal(t, job.StatusRejected, js[0].Status)
	assert.Contains(t, js[0].Reason, "Flux interrompu après 19 octets")
	assert.Equal(t, "rapport", js[0].Attributes["job-name"])
	assert.Equal(t, "alice", js[0].Attributes["requesting-user-name"])
	rc, err := e.jobs.OpenRaw(js[0].ID)
	require.NoError(t, err)
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	assert.Equal(t, "seulement un début", string(got))
	require.Eventually(t, func() bool {
		entries, _ := os.ReadDir(filepath.Join(e.dataDir, "tmp"))
		return len(entries) == 0
	}, 5*time.Second, 20*time.Millisecond, "fichier temporaire supprimé")
}

func TestLPDDisconnectMidJobWithoutControl(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.send("\x03100 dfA1\n")
	require.Equal(t, byte(0), c.reply())
	c.send("partiel")
	_ = c.c.Close()

	js := waitJobs(t, e, 1)
	assert.Equal(t, job.StatusRejected, js[0].Status)
	assert.Contains(t, js[0].Reason, "Flux interrompu après 7 octets")
	assert.Equal(t, "dfA1", js[0].Attributes["document-name"])
}

func TestLPDShutdownMidJob(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	c.send("\x03100 dfA1\n")
	require.Equal(t, byte(0), c.reply())
	c.send("arrêt en cours")
	time.Sleep(50 * time.Millisecond)
	e.stop()

	js := waitJobs(t, e, 1)
	assert.Equal(t, job.StatusRejected, js[0].Status)
	assert.Contains(t, js[0].Reason, "Flux interrompu après 15 octets")
}

func TestLPDRemovesStaleTempFiles(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "tmp")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lpd-12"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ipp-3"), []byte("x"), 0o600))
	NewServer(nil, nil, dataDir, 0, 0, slog.New(slog.DiscardHandler))
	_, err := os.Stat(filepath.Join(dir, "lpd-12"))
	assert.ErrorIs(t, err, os.ErrNotExist, "fichier LPD orphelin supprimé")
	_, err = os.Stat(filepath.Join(dir, "ipp-3"))
	assert.NoError(t, err, "les fichiers IPP ne sont pas concernés")
}

func TestLPDTempDirPrivate(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	assert.Equal(t, byte(0), c.file(0x03, "dfA1", []byte("x")))
	info, err := os.Stat(filepath.Join(e.dataDir, "tmp"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestLPDBadTrailer(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	c.file(0x02, "cfA1", []byte(control))
	c.send("\x035 dfA1\n")
	require.Equal(t, byte(0), c.reply())
	c.send("hello")
	c.send("\x01") // terminateur non nul : abandon du client
	assert.Equal(t, byte(1), c.reply())
	js, _, _ := e.jobs.List(context.Background(), job.Filter{})
	assert.Empty(t, js, "rien n'est ingéré")
	entries, _ := os.ReadDir(filepath.Join(e.dataDir, "tmp"))
	assert.Empty(t, entries)
	assert.Contains(t, e.logs.String(), "terminateur non nul")
}

func TestLPDMultipleDataFiles(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	ctl := "Hclient.example\nPalice\nJrapport\nfdfA001client\nNa.txt\nfdfB001client\nNb.txt\n"
	assert.Equal(t, byte(0), c.file(0x02, "cfA001client", []byte(ctl)))
	assert.Equal(t, byte(0), c.file(0x03, "dfA001client", []byte("premier")))
	assert.Equal(t, byte(0), c.file(0x03, "dfB001client", []byte("second")))

	js := waitJobs(t, e, 2)
	got := map[string]string{}
	for _, j := range js {
		assert.Equal(t, "rapport", j.Attributes["job-name"])
		assert.Equal(t, "alice", j.Attributes["requesting-user-name"])
		rc, err := e.jobs.OpenRaw(j.ID)
		require.NoError(t, err)
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[j.Attributes["document-name"]] = string(b)
	}
	assert.Equal(t, map[string]string{"a.txt": "premier", "b.txt": "second"}, got)
}

func TestLPDDataWithoutControl(t *testing.T) {
	e := newEnv(t, 64<<20)
	c := e.dial(t)
	c.receiveJob("bureau")
	assert.Equal(t, byte(0), c.file(0x03, "dfA001client", []byte("sans contrôle")))
	_ = c.c.Close()

	js := waitJobs(t, e, 1)
	assert.Equal(t, "lpd", js[0].Protocol)
	assert.Equal(t, "dfA001client", js[0].Attributes["document-name"])
	rc, err := e.jobs.OpenRaw(js[0].ID)
	require.NoError(t, err)
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	assert.Equal(t, "sans contrôle", string(b))
	assert.Contains(t, e.logs.String(), "sans fichier de contrôle")
	require.Eventually(t, func() bool {
		entries, _ := os.ReadDir(filepath.Join(e.dataDir, "tmp"))
		return len(entries) == 0
	}, 5*time.Second, 20*time.Millisecond)
}
