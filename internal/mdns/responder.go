package mdns

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
)

const (
	mdnsPort      = 5353
	ttlHost       = 120  // SRV, A, AAAA
	ttlShared     = 4500 // PTR, TXT
	ttlLegacyMax  = 10   // réponses unicast « legacy » (RFC 6762 §6.7)
	cacheFlushBit = 0x8000
	announceDelay = time.Second
	servicesName  = "_services._dns-sd._udp.local."
)

var mdnsGroup4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: mdnsPort}

// instance est un service annoncé : instance DNS-SD, type et sous-types.
type instance struct {
	fqdn     string // <instance échappée>.<type>.local.
	typeName string // _ipp._tcp.local.
	subtypes []string
	port     int
	txt      []string
}

// Responder est un répondeur mDNS / DNS-SD minimal (IPv4 pour les sockets ;
// les enregistrements AAAA sont tout de même servis). Il implémente Registrar.
type Responder struct {
	host   string // nom d'hôte mDNS complet, ex. « printpit.local. »
	iface  string // interface imposée ; vide = toutes les interfaces éligibles
	logger *slog.Logger

	// ipsFn donne les adresses annoncées (remplaçable en test).
	ipsFn func() []net.IP

	mu        sync.Mutex
	instances map[string]*instance

	startMu sync.Mutex
	conn    net.PacketConn
	pc4     *ipv4.PacketConn
	ifaces  []net.Interface
	wg      sync.WaitGroup
	closed  bool
}

// NewResponder crée un répondeur annonçant « <host>.local » ; iface vide =
// toutes les interfaces multicast actives hors loopback et ponts Docker.
// Les sockets ne s'ouvrent qu'au premier Register.
func NewResponder(host, iface string, logger *slog.Logger) *Responder {
	if logger == nil {
		logger = slog.Default()
	}
	r := &Responder{
		host:      dns.Fqdn(strings.TrimSuffix(host, ".") + ".local"),
		iface:     iface,
		logger:    logger,
		instances: map[string]*instance{},
	}
	r.host = strings.Replace(r.host, ".local.local.", ".local.", 1)
	r.ipsFn = r.interfaceIPs
	return r
}

// excludedPrefixes : interfaces virtuelles Docker, jamais annoncées par défaut.
var excludedPrefixes = []string{"docker", "br-", "veth"}

// selectInterfaces retourne les interfaces à utiliser ; un nom inconnu est une erreur.
func selectInterfaces(name string) ([]net.Interface, error) {
	if name != "" {
		ifi, err := net.InterfaceByName(name)
		if err != nil {
			return nil, fmt.Errorf("interface mDNS %q introuvable : %w", name, err)
		}
		return []net.Interface{*ifi}, nil
	}
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []net.Interface
	for _, ifi := range all {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		excluded := false
		for _, p := range excludedPrefixes {
			if strings.HasPrefix(ifi.Name, p) {
				excluded = true
			}
		}
		if !excluded {
			out = append(out, ifi)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("aucune interface multicast disponible pour mDNS")
	}
	return out, nil
}

// interfaceIPs liste les adresses IPv4 et IPv6 globales des interfaces
// retenues (link-local IPv6 ignorées : inutilisables sans zone).
func (r *Responder) interfaceIPs() []net.IP {
	var ips []net.IP
	for _, ifi := range r.ifaces {
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLinkLocalUnicast() && !ipn.IP.IsLoopback() {
				ips = append(ips, ipn.IP)
			}
		}
	}
	return ips
}

// listenMulticast4 ouvre 224.0.0.251:5353 (SO_REUSEADDR/REUSEPORT : coexiste
// avec un avahi ou un autre répondeur de l'hôte) et rejoint le groupe.
func listenMulticast4(ifaces []net.Interface) (net.PacketConn, *ipv4.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			if serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); serr != nil {
				return
			}
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		}); err != nil {
			return err
		}
		return serr
	}}
	conn, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("0.0.0.0:%d", mdnsPort))
	if err != nil {
		return nil, nil, fmt.Errorf("écoute mDNS impossible : %w", err)
	}
	pc := ipv4.NewPacketConn(conn)
	joined := 0
	for i := range ifaces {
		if err := pc.JoinGroup(&ifaces[i], &net.UDPAddr{IP: mdnsGroup4.IP}); err == nil {
			joined++
		}
	}
	if joined == 0 {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("impossible de rejoindre le groupe mDNS sur les interfaces retenues")
	}
	_ = pc.SetMulticastLoopback(true)
	return conn, pc, nil
}

// ensureStarted ouvre le socket au premier besoin ; une erreur est renvoyée
// à chaque appel tant que l'ouverture échoue.
func (r *Responder) ensureStarted() error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if r.closed {
		return fmt.Errorf("répondeur mDNS arrêté")
	}
	if r.conn != nil {
		return nil
	}
	ifaces, err := selectInterfaces(r.iface)
	if err != nil {
		return err
	}
	conn, pc, err := listenMulticast4(ifaces)
	if err != nil {
		return err
	}
	r.ifaces, r.conn, r.pc4 = ifaces, conn, pc
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.serve(conn)
	}()
	r.logger.Info("répondeur mDNS démarré", "hôte", r.host, "interfaces", len(ifaces))
	return nil
}

// Close arrête la lecture et ferme le socket (les annonces doivent avoir été
// retirées avant, via Shutdown des handles).
func (r *Responder) Close() error {
	r.startMu.Lock()
	r.closed = true
	conn := r.conn
	r.startMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	r.wg.Wait()
	return nil
}

// serve lit les paquets du socket et répond jusqu'à sa fermeture.
func (r *Responder) serve(conn net.PacketConn) {
	buf := make([]byte, 9000)
	for {
		n, src, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		var req dns.Msg
		if req.Unpack(buf[:n]) != nil || req.Response {
			continue
		}
		udp, ok := src.(*net.UDPAddr)
		if !ok {
			continue
		}
		legacy := udp.Port != mdnsPort
		resp, unicast := r.respond(&req, legacy)
		if resp == nil {
			continue
		}
		out, err := resp.Pack()
		if err != nil {
			r.logger.Warn("réponse mDNS non sérialisable", "err", err)
			continue
		}
		if unicast || legacy {
			_, _ = conn.WriteTo(out, udp)
		} else {
			r.multicast(conn, out)
		}
	}
}

// multicast émet sur chaque interface retenue.
func (r *Responder) multicast(conn net.PacketConn, b []byte) {
	if r.pc4 == nil {
		return
	}
	r.startMu.Lock()
	defer r.startMu.Unlock()
	for i := range r.ifaces {
		if err := r.pc4.SetMulticastInterface(&r.ifaces[i]); err != nil {
			continue
		}
		if _, err := conn.WriteTo(b, mdnsGroup4); err != nil {
			r.logger.Debug("émission mDNS en échec", "interface", r.ifaces[i].Name, "err", err)
		}
	}
}

// --- construction des enregistrements ---

func escapeLabel(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, ".", `\.`)
}

// truncateUTF8 coupe s à n octets au plus sans casser un caractère UTF-8.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func hdr(name string, t uint16, ttl uint32, flush bool) dns.RR_Header {
	class := uint16(dns.ClassINET)
	if flush {
		class |= cacheFlushBit
	}
	return dns.RR_Header{Name: name, Rrtype: t, Class: class, Ttl: ttl}
}

func (in *instance) ptrs(ttl uint32) []dns.RR {
	rrs := []dns.RR{&dns.PTR{Hdr: hdr(in.typeName, dns.TypePTR, ttl, false), Ptr: in.fqdn}}
	for _, st := range in.subtypes {
		rrs = append(rrs, &dns.PTR{Hdr: hdr(st, dns.TypePTR, ttl, false), Ptr: in.fqdn})
	}
	return rrs
}

func (r *Responder) srv(in *instance, ttl uint32) dns.RR {
	return &dns.SRV{Hdr: hdr(in.fqdn, dns.TypeSRV, ttl, true), Port: uint16(in.port), Target: r.host}
}

func (in *instance) txtRR(ttl uint32) dns.RR {
	parts := make([]string, len(in.txt))
	for i, t := range in.txt {
		parts[i] = truncateUTF8(t, 255)
	}
	if len(parts) == 0 {
		parts = []string{""}
	}
	return &dns.TXT{Hdr: hdr(in.fqdn, dns.TypeTXT, ttl, true), Txt: parts}
}

func (r *Responder) hostRRs(qtype uint16) []dns.RR {
	var rrs []dns.RR
	for _, ip := range r.ipsFn() {
		if v4 := ip.To4(); v4 != nil {
			if qtype == dns.TypeA || qtype == dns.TypeANY {
				rrs = append(rrs, &dns.A{Hdr: hdr(r.host, dns.TypeA, ttlHost, true), A: v4})
			}
		} else if qtype == dns.TypeAAAA || qtype == dns.TypeANY {
			rrs = append(rrs, &dns.AAAA{Hdr: hdr(r.host, dns.TypeAAAA, ttlHost, true), AAAA: ip})
		}
	}
	return rrs
}

func (r *Responder) typesPTR(ttl uint32) []dns.RR {
	seen := map[string]bool{}
	var rrs []dns.RR
	for _, in := range r.instances {
		if !seen[in.typeName] {
			seen[in.typeName] = true
			rrs = append(rrs, &dns.PTR{Hdr: hdr(servicesName, dns.TypePTR, ttl, false), Ptr: in.typeName})
		}
	}
	return rrs
}

// respond compose la réponse à une requête (nil = rien à répondre). unicast
// indique le bit QU. En mode legacy (source ≠ 5353) : ID et question
// recopiés, TTL ≤ 10, pas de bit cache-flush.
func (r *Responder) respond(req *dns.Msg, legacy bool) (resp *dns.Msg, unicast bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var answer, extra []dns.RR
	for _, q := range req.Question {
		if q.Qclass&cacheFlushBit != 0 {
			unicast = true
		}
		if q.Qclass&^cacheFlushBit != dns.ClassINET && q.Qclass&^cacheFlushBit != dns.ClassANY {
			continue
		}
		name := strings.ToLower(q.Name)
		switch {
		case (q.Qtype == dns.TypePTR || q.Qtype == dns.TypeANY) && name == servicesName:
			answer = append(answer, r.typesPTR(ttlShared)...)
		case q.Qtype == dns.TypePTR || q.Qtype == dns.TypeANY:
			for _, in := range r.instances {
				if matchesType(in, name) {
					answer = append(answer, &dns.PTR{Hdr: hdr(q.Name, dns.TypePTR, ttlShared, false), Ptr: in.fqdn})
					extra = append(extra, r.srv(in, ttlHost), in.txtRR(ttlShared))
					extra = append(extra, r.hostRRs(dns.TypeANY)...)
				}
			}
		}
		if in, ok := r.instances[name]; ok {
			if q.Qtype == dns.TypeSRV || q.Qtype == dns.TypeANY {
				answer = append(answer, r.srv(in, ttlHost))
				extra = append(extra, r.hostRRs(dns.TypeANY)...)
			}
			if q.Qtype == dns.TypeTXT || q.Qtype == dns.TypeANY {
				answer = append(answer, in.txtRR(ttlShared))
			}
		}
		if name == strings.ToLower(r.host) && (q.Qtype == dns.TypeA || q.Qtype == dns.TypeAAAA || q.Qtype == dns.TypeANY) {
			answer = append(answer, r.hostRRs(q.Qtype)...)
		}
	}
	if len(answer) == 0 {
		return nil, false
	}
	answer = dedup(answer)
	extra = dedup(subtract(extra, answer))

	resp = new(dns.Msg)
	resp.Response, resp.Authoritative = true, true
	resp.Answer, resp.Extra = answer, extra
	if legacy {
		resp.Id = req.Id
		resp.Question = req.Question
		for _, rr := range append(append([]dns.RR{}, answer...), extra...) {
			h := rr.Header()
			h.Class &^= cacheFlushBit
			h.Ttl = min(h.Ttl, ttlLegacyMax)
		}
	}
	return resp, unicast
}

// matchesType : name est le type de l'instance ou l'un de ses sous-types.
func matchesType(in *instance, name string) bool {
	if strings.ToLower(in.typeName) == name {
		return true
	}
	for _, st := range in.subtypes {
		if strings.ToLower(st) == name {
			return true
		}
	}
	return false
}

func dedup(rrs []dns.RR) []dns.RR {
	seen := map[string]bool{}
	var out []dns.RR
	for _, rr := range rrs {
		k := rr.String()
		if !seen[k] {
			seen[k] = true
			out = append(out, rr)
		}
	}
	return out
}

// subtract retire de rrs les enregistrements déjà présents dans others.
func subtract(rrs, others []dns.RR) []dns.RR {
	in := map[string]bool{}
	for _, rr := range others {
		in[rr.String()] = true
	}
	var out []dns.RR
	for _, rr := range rrs {
		if !in[rr.String()] {
			out = append(out, rr)
		}
	}
	return out
}

// --- Registrar ---

// Register annonce une instance : deux annonces espacées d'une seconde ;
// service peut porter des sous-types (« _ipp._tcp,_universal,_print »).
func (r *Responder) Register(instanceName, service string, port int, txt []string) (Handle, error) {
	if err := r.ensureStarted(); err != nil {
		return nil, err
	}
	parts := splitService(service)
	typeName := dns.Fqdn(parts[0] + ".local")
	in := &instance{
		fqdn:     escapeLabel(truncateUTF8(instanceName, 63)) + "." + typeName,
		typeName: typeName,
		port:     port,
		txt:      txt,
	}
	for _, st := range parts[1:] {
		in.subtypes = append(in.subtypes, st+"._sub."+typeName)
	}
	key := strings.ToLower(in.fqdn)

	r.mu.Lock()
	r.instances[key] = in
	r.mu.Unlock()

	h := &handle{r: r, in: in, key: key, done: make(chan struct{})}
	r.announce(in, false)
	go func() {
		select {
		case <-time.After(announceDelay):
			select {
			case <-h.done:
			default:
				r.announce(in, false)
			}
		case <-h.done:
		}
	}()
	return h, nil
}

func splitService(service string) []string { return strings.Split(service, ",") }

func lower(s string) string { return strings.ToLower(s) }

// goodbyeMsg : PTR, sous-types, SRV et TXT de l'instance à TTL 0 ; jamais les
// enregistrements d'hôte ni _services (d'autres instances peuvent rester).
func goodbyeMsg(r *Responder, in *instance) *dns.Msg {
	msg := new(dns.Msg)
	msg.Response, msg.Authoritative = true, true
	msg.Answer = append(in.ptrs(0), r.srv(in, 0), in.txtRR(0))
	return msg
}

// announce émet une annonce non sollicitée (goodbye : voir goodbyeMsg).
func (r *Responder) announce(in *instance, goodbye bool) {
	msg := goodbyeMsg(r, in)
	if !goodbye {
		msg = new(dns.Msg)
		msg.Response, msg.Authoritative = true, true
		msg.Answer = append(in.ptrs(ttlShared), r.srv(in, ttlHost), in.txtRR(ttlShared))
		msg.Answer = append(msg.Answer, r.hostRRs(dns.TypeANY)...)
		msg.Answer = append(msg.Answer, &dns.PTR{Hdr: hdr(servicesName, dns.TypePTR, ttlShared, false), Ptr: in.typeName})
	}
	out, err := msg.Pack()
	if err != nil {
		r.logger.Warn("annonce mDNS non sérialisable", "instance", in.fqdn, "err", err)
		return
	}
	r.startMu.Lock()
	conn := r.conn
	r.startMu.Unlock()
	if conn != nil {
		r.multicast(conn, out)
	}
}

// handle est une annonce active.
type handle struct {
	r    *Responder
	in   *instance
	key  string
	once sync.Once
	done chan struct{}
}

// Shutdown retire l'instance et envoie son goodbye (PTR, sous-types, SRV, TXT
// à TTL 0) ; les enregistrements d'hôte et _services restent intacts.
func (h *handle) Shutdown() {
	h.once.Do(func() {
		close(h.done)
		h.r.mu.Lock()
		if h.r.instances[h.key] == h.in {
			delete(h.r.instances, h.key)
		}
		h.r.mu.Unlock()
		h.r.announce(h.in, true)
	})
}
