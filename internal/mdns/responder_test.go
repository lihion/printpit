package mdns

import (
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"
)

func testResponder() *Responder {
	r := NewResponder("printpit", "", slog.New(slog.DiscardHandler))
	r.ipsFn = func(int) []net.IP { return []net.IP{net.IPv4(192, 168, 1, 84)} }
	return r
}

// add enregistre une instance sans ouvrir de socket ni émettre.
func add(r *Responder, name, service string, port int) *instance {
	in := newInstance(name, service, port, []string{"txtvers=1", "rp=x"})
	r.instances[in.key] = in
	return in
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

	resp, unicast := r.respond(query("_universal._sub._ipp._tcp.local.", dns.TypePTR), false, 0)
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
	resp, _ = r.respond(query("_ipp._tcp.local.", dns.TypePTR), false, 0)
	require.Equal(t, "_ipp._tcp.local.", resp.Answer[0].Header().Name)
	resp, _ = r.respond(query("_services._dns-sd._udp.local.", dns.TypePTR), false, 0)
	require.Equal(t, "_ipp._tcp.local.", resp.Answer[0].(*dns.PTR).Ptr)
	resp, _ = r.respond(query(in.key, dns.TypeANY), false, 0)
	require.Equal(t, 1, rrTypes(resp.Answer)[dns.TypeSRV])
	require.Equal(t, 1, rrTypes(resp.Answer)[dns.TypeTXT])
	resp, _ = r.respond(query("autre._ipp._tcp.local.", dns.TypeSRV), false, 0)
	require.Nil(t, resp)
}

func TestHostAQuery(t *testing.T) {
	r := testResponder()
	resp, _ := r.respond(query("PrintPit.local.", dns.TypeA), false, 0)
	require.NotNil(t, resp)
	require.Len(t, resp.Answer, 1)
	a := resp.Answer[0].(*dns.A)
	require.Equal(t, "192.168.1.84", a.A.String())
	require.EqualValues(t, ttlHost, a.Hdr.Ttl)
	// Pas d'IPv6 : NSEC en additionnel (A) ou en réponse (AAAA).
	require.Len(t, resp.Extra, 1)
	nsec := resp.Extra[0].(*dns.NSEC)
	require.Equal(t, []uint16{dns.TypeA}, nsec.TypeBitMap)
	resp, _ = r.respond(query("printpit.local.", dns.TypeAAAA), false, 0)
	require.NotNil(t, resp)
	require.IsType(t, &dns.NSEC{}, resp.Answer[0])
}

func TestQUBitUnicast(t *testing.T) {
	r := testResponder()
	q := query("printpit.local.", dns.TypeA)
	q.Question[0].Qclass |= cacheFlushBit
	resp, unicast := r.respond(q, false, 0)
	require.NotNil(t, resp)
	require.True(t, unicast)
}

func TestLegacyUnicastReply(t *testing.T) {
	r := testResponder()
	q := query("printpit.local.", dns.TypeA)
	q.Id = 4242
	resp, _ := r.respond(q, true, 0)
	require.EqualValues(t, 4242, resp.Id)
	require.Equal(t, q.Question, resp.Question)
	rr := resp.Answer[0].Header()
	require.LessOrEqual(t, rr.Ttl, uint32(ttlLegacyMax))
	require.Zero(t, rr.Class&cacheFlushBit)
}

func TestGoodbyeKeepsHostRecords(t *testing.T) {
	r := testResponder()
	add(r, "A", "_ipp._tcp", 631)
	h := r.register("B", "_ipp._tcp", 632, nil)
	h.Shutdown()
	h.Shutdown() // idempotent

	resp, _ := r.respond(query("printpit.local.", dns.TypeA), false, 0)
	require.NotNil(t, resp, "adresse d'hôte toujours servie")
	resp, _ = r.respond(query("_services._dns-sd._udp.local.", dns.TypePTR), false, 0)
	require.NotNil(t, resp, "_services toujours servi : l'autre instance reste")
	resp, _ = r.respond(query("_ipp._tcp.local.", dns.TypePTR), false, 0)
	require.Len(t, resp.Answer, 1)

	// Le message de goodbye ne contient que l'instance, à TTL 0.
	msg := goodbyeMsg(r, h.in)
	require.NotEmpty(t, msg.Answer)
	for _, rr := range msg.Answer {
		require.Zero(t, rr.Header().Ttl)
		require.Contains(t, []uint16{dns.TypePTR, dns.TypeSRV, dns.TypeTXT}, rr.Header().Rrtype)
		require.NotEqual(t, servicesName, rr.Header().Name)
	}
}

// Aucune annonce ne doit suivre le goodbye (course avec la 2e annonce différée).
func TestNoAnnounceAfterGoodbye(t *testing.T) {
	old := announceDelay
	announceDelay = time.Millisecond
	t.Cleanup(func() { announceDelay = old })

	for i := 0; i < 100; i++ {
		r := testResponder()
		var mu sync.Mutex
		var ttls []uint32
		r.onSend = func(m *dns.Msg, _ int) {
			mu.Lock()
			defer mu.Unlock()
			ttls = append(ttls, m.Answer[0].Header().Ttl)
		}
		h := r.register("A", "_ipp._tcp", 631, nil)
		time.Sleep(time.Duration(i%3) * 500 * time.Microsecond)
		h.Shutdown()
		time.Sleep(3 * time.Millisecond)
		mu.Lock()
		require.NotEmpty(t, ttls)
		require.Zero(t, ttls[len(ttls)-1], "le goodbye doit être le dernier message : %v", ttls)
		mu.Unlock()
	}
}

func TestFitMessages(t *testing.T) {
	r := testResponder()
	for i := 0; i < 6; i++ {
		in := add(r, fmt.Sprintf("Imprimante bureau numéro %d", i), "_ipp._tcp,_universal", 631+i)
		in.txt = []string{strings.Repeat("x", 250), strings.Repeat("y", 250), strings.Repeat("z", 250), strings.Repeat("w", 250)}
	}
	resp, _ := r.respond(query("_ipp._tcp.local.", dns.TypePTR), false, 0)
	require.Greater(t, resp.Len(), maxMessage, "la réponse complète est trop grande")
	msgs := fitMessages(resp, maxMessage)
	total := 0
	for _, m := range msgs {
		require.LessOrEqual(t, m.Len(), maxMessage)
		total += len(m.Answer)
	}
	require.Equal(t, 6, total)
	require.Empty(t, msgs[0].Extra, "additionnels supprimés d'abord")

	// Beaucoup de réponses : découpage en plusieurs messages.
	r2 := testResponder()
	for i := 0; i < 40; i++ {
		add(r2, fmt.Sprintf("Une imprimante au nom assez long pour remplir le message %02d", i), "_ipp._tcp", 631)
	}
	resp, _ = r2.respond(query("_ipp._tcp.local.", dns.TypePTR), false, 0)
	msgs = fitMessages(resp, maxMessage)
	require.Greater(t, len(msgs), 1)
	total = 0
	for _, m := range msgs {
		require.LessOrEqual(t, m.Len(), maxMessage)
		total += len(m.Answer)
	}
	require.Equal(t, 40, total)
}

func TestInstanceEscapingAndTruncation(t *testing.T) {
	in := add(testResponder(), `Salle 1.2\x`, "_ipp._tcp", 631)
	fqdn := in.fqdn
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
	add(r, "Même nom (2)", "_ipp._tcp", 632)
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { r.serve(conn, nil); close(done) }()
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

	// Noms d'instance sur le fil (espace, accent, parenthèses) : SRV/TXT/ANY.
	for name, port := range map[string]uint16{"Bureau A4._ipp._tcp.local.": 631, "Même nom (2)._ipp._tcp.local.": 632} {
		for _, qt := range []uint16{dns.TypeSRV, dns.TypeTXT, dns.TypeANY} {
			resp, _, err = c.Exchange(query(name, qt), conn.LocalAddr().String())
			require.NoError(t, err, "%s %d", name, qt)
			require.NotEmpty(t, resp.Answer, "%s %d", name, qt)
			if qt == dns.TypeSRV {
				require.Equal(t, port, resp.Answer[0].(*dns.SRV).Port)
			}
		}
	}
}

func TestMessagesCompressed(t *testing.T) {
	r := testResponder()
	in := add(r, "Bureau A4", "_ipp._tcp,_universal", 631)
	resp, _ := r.respond(query("_ipp._tcp.local.", dns.TypePTR), false, 0)
	for _, m := range append(fitMessages(resp, maxMessage), fitMessages(r.announceMsg(in, 0), maxMessage)...) {
		require.True(t, m.Compress, "compression des noms DNS")
	}
}

// failingConn renvoie une erreur de lecture qui n'est pas une fermeture.
type failingConn struct{ net.PacketConn }

func (failingConn) ReadFrom([]byte) (int, net.Addr, error) {
	return 0, nil, fmt.Errorf("lecture impossible")
}

func TestServeFailureReported(t *testing.T) {
	r := testResponder()
	var got error
	r.OnFailure = func(err error) { got = err }
	r.serve(failingConn{}, nil)
	require.ErrorContains(t, got, "lecture impossible")
	listening, msg := r.Status()
	require.False(t, listening)
	require.Contains(t, msg, "lecture impossible")
}

func TestStatusNotListeningBeforeOpen(t *testing.T) {
	r := testResponder()
	listening, msg := r.Status()
	require.False(t, listening, "socket pas encore ouvert")
	require.Empty(t, msg)
}
