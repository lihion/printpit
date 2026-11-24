package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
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

	// Clés de comparaison (canonical) avec les noms des questions reçues.
	key     string
	typeKey string
	subKeys []string
}

// newInstance construit une instance DNS-SD ; service peut porter des
// sous-types (« _ipp._tcp,_universal,_print »).
func newInstance(name, service string, port int, txt []string) *instance {
	parts := splitService(service)
	typeName := dns.Fqdn(parts[0] + ".local")
	in := &instance{
		fqdn:     escapeLabel(truncateUTF8(name, 63)) + "." + typeName,
		typeName: typeName,
		port:     port,
		txt:      txt,
		typeKey:  canonical(typeName),
	}
	in.key = canonical(in.fqdn)
	for _, st := range parts[1:] {
		sub := st + "._sub." + typeName
		in.subtypes = append(in.subtypes, sub)
		in.subKeys = append(in.subKeys, canonical(sub))
	}
	return in
}

// canonical normalise un nom pour comparaison : miekg/dns ré-échappe les noms
// décodés du fil (« Bureau\ A4 », « \195\170 »), on passe donc par une
// sérialisation puis un décodage avant de mettre en minuscules.
func canonical(n string) string {
	buf := make([]byte, 512)
	off, err := dns.PackDomainName(n, buf, 0, nil, false)
	if err != nil {
		return strings.ToLower(n)
	}
	out, _, err := dns.UnpackDomainName(buf[:off], 0)
	if err != nil {
		return strings.ToLower(n)
	}
	return strings.ToLower(out)
}

// Responder est un répondeur mDNS / DNS-SD minimal (IPv4 pour les sockets ;
// les enregistrements AAAA sont tout de même servis). Il implémente Registrar.
type Responder struct {
	host   string // nom d'hôte mDNS complet, ex. « printpit.local. »
	iface  string // interface imposée ; vide = toutes les interfaces éligibles
	logger *slog.Logger

	// ipsFn donne les adresses annoncées sur une interface (0 = toutes ; remplaçable en test).
	ipsFn func(ifIndex int) []net.IP
	// onSend (test) intercepte les annonces au lieu de les émettre.
	onSend  func(msg *dns.Msg, ifIndex int)
	hostKey string

	// OnFailure (optionnel) est appelé quand la lecture du socket échoue
	// (hors fermeture) : le répondeur ne répond plus aux requêtes.
	OnFailure func(err error)

	mu        sync.Mutex
	instances map[string]*instance

	sendMu  sync.Mutex
	startMu sync.Mutex
	conn    net.PacketConn
	pc4     *ipv4.PacketConn
	ifaces  []net.Interface
	wg      sync.WaitGroup
	closed  bool
	failure error // erreur de lecture qui a arrêté serve (protégé par startMu)
}

// Status donne l'état réel du socket : à l'écoute une fois ouvert et tant que
// la lecture n'a pas échoué ; errMsg décrit l'échec de lecture éventuel.
func (r *Responder) Status() (listening bool, errMsg string) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if r.failure != nil {
		return false, r.failure.Error()
	}
	return r.conn != nil && !r.closed, ""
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
	r.hostKey = canonical(r.host)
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

// interfaceIPs liste les adresses IPv4 et IPv6 globales de l'interface
// d'index ifIndex (0 = toutes les interfaces retenues) ; les link-local IPv6
// sont ignorées : inutilisables sans zone.
func (r *Responder) interfaceIPs(ifIndex int) []net.IP {
	var ips []net.IP
	for _, ifi := range r.ifaces {
		if ifIndex != 0 && ifi.Index != ifIndex {
			continue
		}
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
	// TTL 255 (RFC 6762 §11) et réception de l'interface d'arrivée.
	_ = pc.SetMulticastTTL(255)
	_ = pc.SetTTL(255)
	_ = pc.SetControlMessage(ipv4.FlagInterface, true)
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
		r.serve(conn, pc)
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

// maxMessage est la taille maximale visée d'un message mDNS (hors en-têtes IP/UDP).
const maxMessage = 1400

// serve lit les paquets du socket et répond jusqu'à sa fermeture. Avec pc,
// l'interface d'arrivée est connue : les paquets des autres interfaces sont
// ignorés et la réponse n'utilise que les adresses de cette interface.
func (r *Responder) serve(conn net.PacketConn, pc *ipv4.PacketConn) {
	buf := make([]byte, 9000)
	selected := map[int]bool{}
	for _, ifi := range r.ifaces {
		selected[ifi.Index] = true
	}
	for {
		var (
			n       int
			src     net.Addr
			ifIndex int
			err     error
		)
		if pc != nil {
			var cm *ipv4.ControlMessage
			n, cm, src, err = pc.ReadFrom(buf)
			if cm != nil {
				ifIndex = cm.IfIndex
			}
			if err == nil && !selected[ifIndex] {
				continue
			}
		} else {
			n, src, err = conn.ReadFrom(buf)
		}
		if err != nil {
			r.readFailed(err)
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
		resp, unicast := r.respond(&req, legacy, ifIndex)
		if resp == nil {
			continue
		}
		for _, m := range fitMessages(resp, maxMessage) {
			out, err := m.Pack()
			if err != nil {
				r.logger.Warn("réponse mDNS non sérialisable", "err", err)
				continue
			}
			if unicast || legacy {
				_, _ = conn.WriteTo(out, udp)
			} else {
				r.multicast(out, ifIndex)
			}
		}
	}
}

// readFailed consigne l'erreur de lecture qui arrête serve, sauf fermeture
// volontaire (Close), et la signale à OnFailure.
func (r *Responder) readFailed(err error) {
	r.startMu.Lock()
	if r.closed || errors.Is(err, net.ErrClosed) {
		r.startMu.Unlock()
		return
	}
	r.failure = fmt.Errorf("lecture mDNS : %w", err)
	failure := r.failure
	r.startMu.Unlock()
	r.logger.Error("répondeur mDNS arrêté sur erreur de lecture", "err", err)
	if r.OnFailure != nil {
		r.OnFailure(failure)
	}
}

// fitMessages découpe une réponse en messages d'au plus limit octets : les
// additionnels sautent d'abord, puis les réponses sont réparties.
// Les noms sont compressés (RFC 6762 §18.14), tailles comprises.
func fitMessages(resp *dns.Msg, limit int) []*dns.Msg {
	resp.Compress = true
	if resp.Len() <= limit {
		return []*dns.Msg{resp}
	}
	fresh := func() *dns.Msg {
		m := new(dns.Msg)
		m.Id, m.Response, m.Authoritative, m.Question = resp.Id, resp.Response, resp.Authoritative, resp.Question
		m.Compress = true
		return m
	}
	whole := fresh()
	whole.Answer = resp.Answer
	if whole.Len() <= limit {
		return []*dns.Msg{whole}
	}
	var out []*dns.Msg
	cur := fresh()
	for _, rr := range resp.Answer {
		cur.Answer = append(cur.Answer, rr)
		if cur.Len() > limit && len(cur.Answer) > 1 {
			cur.Answer = cur.Answer[:len(cur.Answer)-1]
			out = append(out, cur)
			cur = fresh()
			cur.Answer = []dns.RR{rr}
		}
	}
	return append(out, cur)
}

// multicast émet sur l'interface ifIndex, ou sur toutes les interfaces retenues si 0.
func (r *Responder) multicast(b []byte, ifIndex int) {
	r.startMu.Lock()
	conn, pc, ifaces := r.conn, r.pc4, r.ifaces
	r.startMu.Unlock()
	if pc == nil {
		return
	}
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	for i := range ifaces {
		if ifIndex != 0 && ifaces[i].Index != ifIndex {
			continue
		}
		if err := pc.SetMulticastInterface(&ifaces[i]); err != nil {
			continue
		}
		if _, err := conn.WriteTo(b, mdnsGroup4); err != nil {
			r.logger.Debug("émission mDNS en échec", "interface", ifaces[i].Name, "err", err)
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

// hostRRs retourne les A/AAAA de l'hôte pour l'interface ifIndex.
func (r *Responder) hostRRs(qtype uint16, ifIndex int) []dns.RR {
	var rrs []dns.RR
	for _, ip := range r.ipsFn(ifIndex) {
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

// hostNSEC affirme l'absence d'AAAA (RFC 6762 §6.1) quand l'interface n'a
// pas d'adresse IPv6 ; nil sinon (ou sans aucune adresse).
func (r *Responder) hostNSEC(ifIndex int) []dns.RR {
	var v4, v6 bool
	for _, ip := range r.ipsFn(ifIndex) {
		if ip.To4() != nil {
			v4 = true
		} else {
			v6 = true
		}
	}
	if v6 || !v4 {
		return nil
	}
	return []dns.RR{&dns.NSEC{
		Hdr:        hdr(r.host, dns.TypeNSEC, ttlHost, true),
		NextDomain: r.host,
		TypeBitMap: []uint16{dns.TypeA},
	}}
}

// hostExtra : adresses de l'hôte (+ NSEC) pour les additionnels.
func (r *Responder) hostExtra(ifIndex int) []dns.RR {
	return append(r.hostRRs(dns.TypeANY, ifIndex), r.hostNSEC(ifIndex)...)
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

// respond compose la réponse à une requête reçue sur l'interface ifIndex
// (0 = inconnue : toutes les adresses). nil = rien à répondre. unicast
// indique le bit QU. En mode legacy (source ≠ 5353) : ID et question
// recopiés, TTL ≤ 10, pas de bit cache-flush.
func (r *Responder) respond(req *dns.Msg, legacy bool, ifIndex int) (resp *dns.Msg, unicast bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var answer, extra []dns.RR
	for _, q := range req.Question {
		if q.Qclass&cacheFlushBit != 0 {
			unicast = true
		}
		if class := q.Qclass &^ cacheFlushBit; class != dns.ClassINET && class != dns.ClassANY {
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
					extra = append(extra, r.hostExtra(ifIndex)...)
				}
			}
		}
		if in, ok := r.instances[name]; ok {
			if q.Qtype == dns.TypeSRV || q.Qtype == dns.TypeANY {
				answer = append(answer, r.srv(in, ttlHost))
				extra = append(extra, r.hostExtra(ifIndex)...)
			}
			if q.Qtype == dns.TypeTXT || q.Qtype == dns.TypeANY {
				answer = append(answer, in.txtRR(ttlShared))
			}
		}
		if name == r.hostKey {
			switch q.Qtype {
			case dns.TypeA:
				answer = append(answer, r.hostRRs(dns.TypeA, ifIndex)...)
				extra = append(extra, r.hostNSEC(ifIndex)...)
			case dns.TypeAAAA:
				if rrs := r.hostRRs(dns.TypeAAAA, ifIndex); len(rrs) > 0 {
					answer = append(answer, rrs...)
				} else {
					answer = append(answer, r.hostNSEC(ifIndex)...)
				}
			case dns.TypeANY:
				answer = append(answer, r.hostRRs(dns.TypeANY, ifIndex)...)
				extra = append(extra, r.hostNSEC(ifIndex)...)
			}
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
	return name == in.typeKey || slices.Contains(in.subKeys, name)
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

// announceDelay sépare les deux annonces initiales (variable : abaissée par les tests).
var announceDelay = time.Second

// Register annonce une instance : deux annonces espacées d'une seconde ;
// service peut porter des sous-types (« _ipp._tcp,_universal,_print »).
func (r *Responder) Register(instanceName, service string, port int, txt []string) (Handle, error) {
	if err := r.ensureStarted(); err != nil {
		return nil, err
	}
	return r.register(instanceName, service, port, txt), nil
}

func (r *Responder) register(instanceName, service string, port int, txt []string) *handle {
	in := newInstance(instanceName, service, port, txt)
	r.mu.Lock()
	r.instances[in.key] = in
	r.mu.Unlock()

	h := &handle{r: r, in: in}
	h.announce()
	go func() {
		time.Sleep(announceDelay)
		h.announce()
	}()
	return h
}

func splitService(service string) []string { return strings.Split(service, ",") }

// goodbyeMsg : PTR, sous-types, SRV et TXT de l'instance à TTL 0 ; jamais les
// enregistrements d'hôte ni _services (d'autres instances peuvent rester).
func goodbyeMsg(r *Responder, in *instance) *dns.Msg {
	msg := new(dns.Msg)
	msg.Response, msg.Authoritative = true, true
	msg.Answer = append(in.ptrs(0), r.srv(in, 0), in.txtRR(0))
	return msg
}

// announceMsg : annonce non sollicitée avec les adresses de l'interface ifIndex.
func (r *Responder) announceMsg(in *instance, ifIndex int) *dns.Msg {
	msg := new(dns.Msg)
	msg.Response, msg.Authoritative = true, true
	msg.Answer = append(in.ptrs(ttlShared), r.srv(in, ttlHost), in.txtRR(ttlShared))
	msg.Answer = append(msg.Answer, r.hostRRs(dns.TypeANY, ifIndex)...)
	msg.Answer = append(msg.Answer, r.hostNSEC(ifIndex)...)
	msg.Answer = append(msg.Answer, &dns.PTR{Hdr: hdr(servicesName, dns.TypePTR, ttlShared, false), Ptr: in.typeName})
	return msg
}

// emit envoie un message multicast (ou le confie au crochet de test).
func (r *Responder) emit(msg *dns.Msg, ifIndex int) {
	if r.onSend != nil {
		r.onSend(msg, ifIndex)
		return
	}
	for _, m := range fitMessages(msg, maxMessage) {
		out, err := m.Pack()
		if err != nil {
			r.logger.Warn("annonce mDNS non sérialisable", "err", err)
			continue
		}
		r.multicast(out, ifIndex)
	}
}

// targets : interfaces d'émission (une seule entrée 0 tant que rien n'est ouvert).
func (r *Responder) targets() []int {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if len(r.ifaces) == 0 {
		return []int{0}
	}
	idx := make([]int, len(r.ifaces))
	for i, ifi := range r.ifaces {
		idx[i] = ifi.Index
	}
	return idx
}

// handle est une annonce active.
type handle struct {
	r  *Responder
	in *instance

	mu   sync.Mutex // sérialise annonces et goodbye
	down bool
}

// announce émet l'annonce sur chaque interface, sauf après Shutdown.
func (h *handle) announce() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return
	}
	for _, idx := range h.r.targets() {
		h.r.emit(h.r.announceMsg(h.in, idx), idx)
	}
}

// Shutdown retire l'instance et envoie son goodbye (PTR, sous-types, SRV, TXT
// à TTL 0) ; les enregistrements d'hôte et _services restent intacts.
func (h *handle) Shutdown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return
	}
	h.down = true
	h.r.mu.Lock()
	if h.r.instances[h.in.key] == h.in {
		delete(h.r.instances, h.in.key)
	}
	h.r.mu.Unlock()
	for _, idx := range h.r.targets() {
		h.r.emit(goodbyeMsg(h.r, h.in), idx)
	}
}
