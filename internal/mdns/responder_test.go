package mdns

import (
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"
)

func testResponder() *Responder {
	r := NewResponder("printpit", "", slog.New(slog.DiscardHandler))
	r.ipsFn = func() []net.IP { return []net.IP{net.IPv4(192, 168, 1, 84)} }
	return r
}

// add enregistre une instance sans ouvrir de socket.
func add(r *Responder, name, service string, port int) *instance {
	h, _ := registerOffline(r, name, service, port)
	return h
}

func registerOffline(r *Responder, name, service string, port int) (*instance, string) {
	parts := splitService(service)
	typeName := dns.Fqdn(parts[0] + ".local")
	in := &instance{fqdn: escapeLabel(name) + "." + typeName, typeName: typeName, port: port, txt: []string{"txtvers=1", "rp=x"}}
	for _, st := range parts[1:] {
		in.subtypes = append(in.subtypes, st+"._sub."+typeName)
	}
	r.instances[lower(in.fqdn)] = in
	return in, in.fqdn
}

func query(name string, qtype uint16) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(name, qtype)
	return m
}

func rrTypes(rrs []dns.RR) map[uint16]int {
	out := map[uint16]int{}
	for _, rr := range rrs {
		out[rr.Header().Rrtype]++
	}
	return out
}

func TestSubtypePTRQuery(t *testing.T) {
	r := testResponder()
	in := add(r, "Bureau A4", "_ipp._tcp,_universal,_print", 631)

	resp, unicast := r.respond(query("_universal._sub._ipp._tcp.local.", dns.TypePTR), false)
	require.NotNil(t, resp)
	require.False(t, unicast)
	require.Len(t, resp.Answer, 1)
	ptr := resp.Answer[0].(*dns.PTR)
	require.Equal(t, "_universal._sub._ipp._tcp.local.", ptr.Hdr.Name)
	require.Equal(t, in.fqdn, ptr.Ptr)
	require.EqualValues(t, ttlShared, ptr.Hdr.Ttl)
	got := rrTypes(resp.Extra)
	require.Equal(t, 1, got[dns.TypeSRV])
	require.Equal(t, 1, got[dns.TypeTXT])
	require.Equal(t, 1, got[dns.TypeA])
	srv := resp.Extra[0].(*dns.SRV)
	require.Equal(t, "printpit.local.", srv.Target)
	require.EqualValues(t, 631, srv.Port)
	require.NotZero(t, srv.Hdr.Class&cacheFlushBit)

	// Type de base, _services et instance.
	resp, _ = r.respond(query("_ipp._tcp.local.", dns.TypePTR), false)
	require.Equal(t, "_ipp._tcp.local.", resp.Answer[0].Header().Name)
	resp, _ = r.respond(query("_services._dns-sd._udp.local.", dns.TypePTR), false)
	require.Equal(t, "_ipp._tcp.local.", resp.Answer[0].(*dns.PTR).Ptr)
	resp, _ = r.respond(query(in.fqdn, dns.TypeANY), false)
	require.Equal(t, 1, rrTypes(resp.Answer)[dns.TypeSRV])
	require.Equal(t, 1, rrTypes(resp.Answer)[dns.TypeTXT])
	resp, _ = r.respond(query("autre._ipp._tcp.local.", dns.TypeSRV), false)
	require.Nil(t, resp)
}

func TestHostAQuery(t *testing.T) {
	r := testResponder()
	resp, _ := r.respond(query("PrintPit.local.", dns.TypeA), false)
	require.NotNil(t, resp)
	require.Len(t, resp.Answer, 1)
	a := resp.Answer[0].(*dns.A)
	require.Equal(t, "192.168.1.84", a.A.String())
	require.EqualValues(t, ttlHost, a.Hdr.Ttl)
	resp, _ = r.respond(query("printpit.local.", dns.TypeAAAA), false)
	require.Nil(t, resp)
}

func TestQUBitUnicast(t *testing.T) {
	r := testResponder()
	q := query("printpit.local.", dns.TypeA)
	q.Question[0].Qclass |= cacheFlushBit
	resp, unicast := r.respond(q, false)
	require.NotNil(t, resp)
	require.True(t, unicast)
}

func TestLegacyUnicastReply(t *testing.T) {
	r := testResponder()
	q := query("printpit.local.", dns.TypeA)
	q.Id = 4242
	resp, _ := r.respond(q, true)
	require.EqualValues(t, 4242, resp.Id)
	require.Equal(t, q.Question, resp.Question)
	rr := resp.Answer[0].Header()
	require.LessOrEqual(t, rr.Ttl, uint32(ttlLegacyMax))
	require.Zero(t, rr.Class&cacheFlushBit)
}

func TestGoodbyeKeepsHostRecords(t *testing.T) {
	r := testResponder()
	add(r, "A", "_ipp._tcp", 631)
	in := add(r, "B", "_ipp._tcp", 632)
	h := &handle{r: r, in: in, key: lower(in.fqdn), done: make(chan struct{})}
	h.Shutdown()
	h.Shutdown() // idempotent

	resp, _ := r.respond(query("printpit.local.", dns.TypeA), false)
	require.NotNil(t, resp, "adresse d'hôte toujours servie")
	resp, _ = r.respond(query("_services._dns-sd._udp.local.", dns.TypePTR), false)
	require.NotNil(t, resp, "_services toujours servi : l'autre instance reste")
	resp, _ = r.respond(query("_ipp._tcp.local.", dns.TypePTR), false)
	require.Len(t, resp.Answer, 1)

	// Le message de goodbye ne contient que l'instance, à TTL 0.
	msg := goodbyeMsg(r, in)
	require.NotEmpty(t, msg.Answer)
	for _, rr := range msg.Answer {
		require.Zero(t, rr.Header().Ttl)
		require.Contains(t, []uint16{dns.TypePTR, dns.TypeSRV, dns.TypeTXT}, rr.Header().Rrtype)
		require.NotEqual(t, servicesName, rr.Header().Name)
	}
}

func TestInstanceEscapingAndTruncation(t *testing.T) {
	in, fqdn := registerOffline(testResponder(), `Salle 1.2\x`, "_ipp._tcp", 631)
	require.Equal(t, `Salle 1\.2\\x._ipp._tcp.local.`, fqdn)
	require.Equal(t, fqdn, in.fqdn)

	long := ""
	for len(long) < 70 {
		long += "é"
	}
	got := truncateUTF8(long, 63)
	require.LessOrEqual(t, len(got), 63)
	require.True(t, len(got)%2 == 0, "pas de caractère coupé")

	// Message sérialisable avec le nom échappé.
	_, err := (&dns.Msg{Answer: []dns.RR{in.txtRR(10)}}).Pack()
	require.NoError(t, err)
	// TXT > 255 octets tronqué.
	in.txt = []string{string(make([]byte, 300))}
	require.Len(t, in.txtRR(10).(*dns.TXT).Txt[0], 255)
}

// Intégration : socket UDP local (hors multicast) et client miekg/dns en
// legacy unicast.
func TestServeLegacyUnicast(t *testing.T) {
	r := testResponder()
	add(r, "Bureau A4", "_ipp._tcp,_universal", 631)
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { r.serve(conn); close(done) }()
	t.Cleanup(func() { _ = conn.Close(); <-done })

	c := &dns.Client{Net: "udp", Timeout: 2 * time.Second}
	resp, _, err := c.Exchange(query("_universal._sub._ipp._tcp.local.", dns.TypePTR), conn.LocalAddr().String())
	require.NoError(t, err)
	require.Len(t, resp.Answer, 1)
	require.Equal(t, "_universal._sub._ipp._tcp.local.", resp.Answer[0].Header().Name)
	require.NotEmpty(t, resp.Extra)

	resp, _, err = c.Exchange(query("printpit.local.", dns.TypeA), conn.LocalAddr().String())
	require.NoError(t, err)
	require.Equal(t, "192.168.1.84", resp.Answer[0].(*dns.A).A.String())
}
