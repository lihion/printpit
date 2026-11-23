package snmp

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
)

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
	port     uint16
	printers *printer.Service
	logs     *syncBuffer
}

// newEnv démarre un agent sur un port UDP local avec deux imprimantes
// (« alpha » et « bureau », triées par slug : alpha est la première).
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	printers := printer.NewService(st, events.NewBus())
	require.NoError(t, printers.Load(ctx))

	base := officePrinter(t)
	base.Raw.Enabled = false
	for _, slug := range []string{"bureau", "alpha"} {
		p := base
		p.Slug = slug
		p.Name = "Imprimante " + slug
		p.UUID = printer.ConfigUUID(slug)
		_, err := printers.Create(ctx, p)
		require.NoError(t, err)
	}

	logs := &syncBuffer{}
	agent := NewAgent(printers, "public", slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = agent.Serve(sctx, conn); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &env{port: uint16(conn.LocalAddr().(*net.UDPAddr).Port), printers: printers, logs: logs}
}

func (e *env) client(t *testing.T, community string, version gosnmp.SnmpVersion) *gosnmp.GoSNMP {
	t.Helper()
	g := &gosnmp.GoSNMP{
		Target:    "127.0.0.1",
		Port:      e.port,
		Community: community,
		Version:   version,
		Timeout:   500 * time.Millisecond,
		Retries:   0,
	}
	require.NoError(t, g.Connect())
	t.Cleanup(func() { _ = g.Conn.Close() })
	return g
}

func TestAgentGet(t *testing.T) {
	e := newEnv(t)
	for _, v := range []gosnmp.SnmpVersion{gosnmp.Version2c, gosnmp.Version1} {
		g := e.client(t, "public", v)
		res, err := g.Get([]string{"1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.25.3.5.1.2.1"})
		require.NoError(t, err)
		require.Len(t, res.Variables, 2)
		assert.Equal(t, "HP LaserJet Pro M479fdw", string(res.Variables[0].Value.([]byte)))
		assert.Equal(t, []byte{0, 0}, res.Variables[1].Value)
	}
}

func TestAgentGetMissing(t *testing.T) {
	e := newEnv(t)
	g2 := e.client(t, "public", gosnmp.Version2c)
	res, err := g2.Get([]string{"1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.99.9.9"})
	require.NoError(t, err)
	assert.Equal(t, gosnmp.NoError, res.Error)
	assert.Equal(t, gosnmp.NoSuchObject, res.Variables[1].Type)
	assert.Equal(t, gosnmp.OctetString, res.Variables[0].Type)

	g1 := e.client(t, "public", gosnmp.Version1)
	res, err = g1.Get([]string{"1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.99.9.9"})
	require.NoError(t, err)
	assert.Equal(t, gosnmp.NoSuchName, res.Error)
	assert.EqualValues(t, 2, res.ErrorIndex)
}

func TestAgentGetNextWalk(t *testing.T) {
	e := newEnv(t)
	for _, v := range []gosnmp.SnmpVersion{gosnmp.Version2c, gosnmp.Version1} {
		g := e.client(t, "public", v)
		pdus, err := g.WalkAll("1.3.6.1.2.1.25.3")
		require.NoError(t, err)
		var names []string
		for _, p := range pdus {
			names = append(names, p.Name)
		}
		assert.Equal(t, []string{
			".1.3.6.1.2.1.25.3.2.1.3.1",
			".1.3.6.1.2.1.25.3.2.1.5.1",
			".1.3.6.1.2.1.25.3.5.1.1.1",
			".1.3.6.1.2.1.25.3.5.1.2.1",
		}, names)
	}
}

func TestAgentEndOfMib(t *testing.T) {
	e := newEnv(t)
	g := e.client(t, "public", gosnmp.Version2c)
	res, err := g.GetNext([]string{"1.3.6.1.2.1.43.8.2.1.12.1.1"})
	require.NoError(t, err)
	assert.Equal(t, gosnmp.EndOfMibView, res.Variables[0].Type)

	g1 := e.client(t, "public", gosnmp.Version1)
	res, err = g1.GetNext([]string{"1.3.6.1.2.1.43.8.2.1.12.1.1"})
	require.NoError(t, err)
	assert.Equal(t, gosnmp.NoSuchName, res.Error)

	// Union triée : après hrDeviceStatus vient hrPrinterStatus, avant prt*.
	res, err = g.GetNext([]string{"1.3.6.1.2.1.25.3.2.1.5.1"})
	require.NoError(t, err)
	assert.Equal(t, ".1.3.6.1.2.1.25.3.5.1.1.1", res.Variables[0].Name)
	res, err = g.GetNext([]string{"1.3.6.1.2.1.25.3.5.1.2.1"})
	require.NoError(t, err)
	assert.Equal(t, ".1.3.6.1.2.1.43.5.1.1.17.1", res.Variables[0].Name)
}

func TestAgentGetBulk(t *testing.T) {
	e := newEnv(t)
	g := e.client(t, "public", gosnmp.Version2c)
	// 1 non-répéteur (sysDescr suivant = sysObjectID) + 1 répéteur, 3 répétitions.
	res, err := g.GetBulk([]string{"1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.25.3.2.1.5.1"}, 1, 3)
	require.NoError(t, err)
	var names []string
	for _, v := range res.Variables {
		names = append(names, v.Name)
	}
	assert.Equal(t, []string{
		".1.3.6.1.2.1.1.2.0",
		".1.3.6.1.2.1.25.3.5.1.1.1",
		".1.3.6.1.2.1.25.3.5.1.2.1",
		".1.3.6.1.2.1.43.5.1.1.17.1",
	}, names)
}

func TestAgentCommunitySelectsPrinter(t *testing.T) {
	e := newEnv(t)
	// Communauté générique : première imprimante par slug (alpha).
	g := e.client(t, "public", gosnmp.Version2c)
	res, err := g.Get([]string{"1.3.6.1.2.1.1.5.0"})
	require.NoError(t, err)
	assert.Equal(t, "Imprimante alpha", string(res.Variables[0].Value.([]byte)))
	// Communauté = slug.
	g = e.client(t, "bureau", gosnmp.Version2c)
	res, err = g.Get([]string{"1.3.6.1.2.1.1.5.0"})
	require.NoError(t, err)
	assert.Equal(t, "Imprimante bureau", string(res.Variables[0].Value.([]byte)))
}

func TestAgentWrongCommunitySilent(t *testing.T) {
	e := newEnv(t)
	g := e.client(t, "secret", gosnmp.Version2c)
	_, err := g.Get([]string{"1.3.6.1.2.1.1.1.0"})
	require.Error(t, err)
	// L'agent reste utilisable après un paquet refusé.
	g = e.client(t, "public", gosnmp.Version2c)
	_, err = g.Get([]string{"1.3.6.1.2.1.1.1.0"})
	require.NoError(t, err)
}

func TestAgentSetReadOnly(t *testing.T) {
	e := newEnv(t)
	pdu := gosnmp.SnmpPDU{Name: "1.3.6.1.2.1.1.5.0", Type: gosnmp.OctetString, Value: "x"}
	g2 := e.client(t, "public", gosnmp.Version2c)
	res, err := g2.Set([]gosnmp.SnmpPDU{pdu})
	require.NoError(t, err)
	assert.Equal(t, gosnmp.NoAccess, res.Error)
	g1 := e.client(t, "public", gosnmp.Version1)
	res, err = g1.Set([]gosnmp.SnmpPDU{pdu})
	require.NoError(t, err)
	assert.Equal(t, gosnmp.ReadOnly, res.Error)
	// Valeur inchangée.
	res, err = g2.Get([]string{"1.3.6.1.2.1.1.5.0"})
	require.NoError(t, err)
	assert.Equal(t, "Imprimante alpha", string(res.Variables[0].Value.([]byte)))
}

func TestAgentFaultState(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, err := e.printers.SetFault(ctx, "alpha", printer.Fault{Type: printer.FaultDoorOpen})
	require.NoError(t, err)
	g := e.client(t, "public", gosnmp.Version2c)
	res, err := g.Get([]string{"1.3.6.1.2.1.25.3.2.1.5.1", "1.3.6.1.2.1.25.3.5.1.2.1"})
	require.NoError(t, err)
	assert.Equal(t, 5, res.Variables[0].Value)
	assert.Equal(t, []byte{0x08, 0x00}, res.Variables[1].Value)
}

func TestAgentDoesNotConsumeOnceFault(t *testing.T) {
	e := newEnv(t)
	_, err := e.printers.SetFault(context.Background(), "alpha", printer.Fault{Type: printer.FaultReject, Once: true})
	require.NoError(t, err)
	g := e.client(t, "public", gosnmp.Version2c)
	for range 3 {
		_, err = g.Get([]string{"1.3.6.1.2.1.25.3.2.1.5.1"})
		require.NoError(t, err)
	}
	p, ok := e.printers.Get("alpha")
	require.True(t, ok)
	require.NotNil(t, p.Fault, "une lecture SNMP ne doit pas consommer la panne once")
}

func TestAgentIgnoresBadPackets(t *testing.T) {
	e := newEnv(t)
	c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", itoa(e.port)))
	require.NoError(t, err)
	defer c.Close()
	// Déchet, paquet tronqué, et en-tête SNMPv3 (version 3) : aucune réponse.
	for _, b := range [][]byte{
		{0xff, 0x00, 0x01},
		{0x30, 0x05, 0x02, 0x01},
		{0x30, 0x0e, 0x02, 0x01, 0x03, 0x30, 0x09, 0x02, 0x01, 0x01, 0x02, 0x01, 0x00, 0x04, 0x00},
	} {
		_, err = c.Write(b)
		require.NoError(t, err)
	}
	_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 1500)
	_, err = c.Read(buf)
	require.Error(t, err, "aucune réponse attendue")

	// L'agent répond toujours ensuite.
	g := e.client(t, "public", gosnmp.Version2c)
	_, err = g.Get([]string{"1.3.6.1.2.1.1.1.0"})
	require.NoError(t, err)
	assert.Contains(t, e.logs.String(), "level=DEBUG")
}

func itoa(p uint16) string { return strconv.Itoa(int(p)) }

func TestGetBulkCapsRepetitions(t *testing.T) {
	var mib []Var
	for i := range 200 {
		mib = append(mib, Var{OID: "1.3.6.1.4.1.99." + strconv.Itoa(1000+i), Type: gosnmp.Integer, Value: i})
	}
	req := &gosnmp.SnmpPacket{MaxRepetitions: 1000, Variables: []gosnmp.SnmpPDU{{Name: ".1.3.6.1.4.1.99"}}}
	assert.Len(t, getBulk(mib, req), maxRepetitions)
}

func TestAgentGetBulkFitsInDatagram(t *testing.T) {
	e := newEnv(t)
	// 20 répéteurs depuis la racine, 50 répétitions : bien plus que 1472 octets
	// sans troncature ; l'agent renvoie moins de variables plutôt qu'échouer.
	var vars []gosnmp.SnmpPDU
	for range 20 {
		vars = append(vars, gosnmp.SnmpPDU{Name: ".1.3", Type: gosnmp.Null})
	}
	req := &gosnmp.SnmpPacket{
		Version:        gosnmp.Version2c,
		Community:      "public",
		PDUType:        gosnmp.GetBulkRequest,
		RequestID:      7,
		MaxRepetitions: 50,
		Variables:      vars,
	}
	data, err := req.MarshalMsg()
	require.NoError(t, err)
	c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", itoa(e.port)))
	require.NoError(t, err)
	defer c.Close()
	_, err = c.Write(data)
	require.NoError(t, err)
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 65535)
	n, err := c.Read(buf)
	require.NoError(t, err)
	assert.LessOrEqual(t, n, maxResponseSize)

	resp, err := (&gosnmp.GoSNMP{Version: gosnmp.Version2c}).SnmpDecodePacket(buf[:n])
	require.NoError(t, err)
	assert.Equal(t, gosnmp.NoError, resp.Error)
	assert.NotEmpty(t, resp.Variables)
	// Premier tour : les 20 répéteurs reçoivent la première variable de la MIB.
	assert.Equal(t, ".1.3.6.1.2.1.1.1.0", resp.Variables[0].Name)
}
