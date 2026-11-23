package snmp

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sort"

	"github.com/gosnmp/gosnmp"

	"github.com/printpit/printpit/internal/printer"
)

const (
	// maxPacket borne la taille d'un datagramme lu.
	maxPacket = 65535
	// maxRepetitions plafonne le MaxRepetitions d'un GetBulk.
	maxRepetitions = 64
	// maxResponseSize borne une réponse GetBulk (MTU Ethernet moins en-têtes IP/UDP).
	maxResponseSize = 1472
)

// Agent est l'agent SNMP v1/v2c en lecture seule. Une seule adresse sert
// toutes les imprimantes : la communauté désigne celle qui répond.
type Agent struct {
	printers  *printer.Service
	community string
	logger    *slog.Logger
	decoder   *gosnmp.GoSNMP
}

// NewAgent crée l'agent. community est la communauté générique
// (PRINTPIT_SNMP_COMMUNITY) ; le slug d'une imprimante est aussi accepté.
func NewAgent(printers *printer.Service, community string, logger *slog.Logger) *Agent {
	if logger == nil {
		logger = slog.Default()
	}
	return &Agent{
		printers:  printers,
		community: community,
		logger:    logger,
		decoder:   &gosnmp.GoSNMP{Version: gosnmp.Version2c},
	}
}

// Serve traite les requêtes reçues sur conn jusqu'à l'annulation de ctx
// (conn est alors fermée). Un paquet invalide n'arrête jamais l'agent.
func (a *Agent) Serve(ctx context.Context, conn net.PacketConn) error {
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopped:
		}
	}()

	buf := make([]byte, maxPacket)
	for {
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		resp := a.handle(buf[:n], addr)
		if resp == nil {
			continue
		}
		if _, err := conn.WriteTo(resp, addr); err != nil {
			a.logger.Debug("écriture SNMP en échec", "pair", addr.String(), "err", err)
		}
	}
}

// peekVersion lit la version SNMP de l'en-tête sans décoder le reste.
func peekVersion(b []byte) (int, bool) {
	if len(b) < 5 || b[0] != 0x30 {
		return 0, false
	}
	i := 2
	if b[1]&0x80 != 0 {
		i = 2 + int(b[1]&0x7f)
	}
	if len(b) < i+3 || b[i] != 0x02 || b[i+1] != 0x01 {
		return 0, false
	}
	return int(b[i+2]), true
}

// handle décode une requête et renvoie la réponse encodée, ou nil si le
// paquet doit être ignoré (malformé, version non supportée, communauté inconnue).
func (a *Agent) handle(data []byte, addr net.Addr) (out []byte) {
	defer func() {
		if r := recover(); r != nil {
			a.logger.Debug("paquet SNMP ignoré (panique au décodage)", "pair", addr.String(), "panique", r)
			out = nil
		}
	}()
	version, ok := peekVersion(data)
	if !ok || (version != int(gosnmp.Version1) && version != int(gosnmp.Version2c)) {
		a.logger.Debug("paquet SNMP ignoré (malformé ou version non supportée)", "pair", addr.String(), "version", version)
		return nil
	}
	req, err := a.decoder.SnmpDecodePacket(data)
	if err != nil {
		a.logger.Debug("paquet SNMP ignoré (décodage impossible)", "pair", addr.String(), "err", err)
		return nil
	}
	p, ok := a.selectPrinter(req.Community)
	if !ok {
		a.logger.Debug("paquet SNMP ignoré (communauté inconnue)", "pair", addr.String())
		return nil
	}

	resp := &gosnmp.SnmpPacket{
		Version:   req.Version,
		Community: req.Community,
		PDUType:   gosnmp.GetResponse,
		RequestID: req.RequestID,
	}
	v1 := req.Version == gosnmp.Version1
	mib := MIB(p)

	switch req.PDUType {
	case gosnmp.GetRequest:
		resp.Variables, resp.Error, resp.ErrorIndex = get(mib, req.Variables, v1)
	case gosnmp.GetNextRequest:
		resp.Variables, resp.Error, resp.ErrorIndex = getNext(mib, req.Variables, v1)
	case gosnmp.GetBulkRequest:
		if v1 {
			a.logger.Debug("GetBulk ignoré en SNMPv1", "pair", addr.String())
			return nil
		}
		resp.Variables = getBulk(mib, req)
	case gosnmp.SetRequest:
		// Agent en lecture seule : les variables sont renvoyées telles quelles.
		resp.Variables = req.Variables
		resp.Error, resp.ErrorIndex = gosnmp.NoAccess, 1
		if v1 {
			resp.Error = gosnmp.ReadOnly
		}
	default:
		a.logger.Debug("PDU SNMP ignorée", "pair", addr.String(), "type", req.PDUType.String())
		return nil
	}

	if req.PDUType == gosnmp.GetBulkRequest {
		out, err = fitBulk(resp)
	} else {
		out, err = resp.MarshalMsg()
	}
	if err != nil {
		a.logger.Debug("encodage de la réponse SNMP impossible", "pair", addr.String(), "err", err)
		return nil
	}
	return out
}

// fitBulk encode la réponse GetBulk en retirant les dernières variables tant
// qu'elle dépasse maxResponseSize (RFC 3416 §4.2.3 : moins de variables plutôt
// qu'un échec). Si même sans variable elle est trop grande : tooBig.
func fitBulk(resp *gosnmp.SnmpPacket) ([]byte, error) {
	all := resp.Variables
	encode := func(n int) ([]byte, error) {
		resp.Variables = all[:n]
		return resp.MarshalMsg()
	}
	out, err := encode(len(all))
	if err != nil || len(out) <= maxResponseSize {
		return out, err
	}
	// Recherche dichotomique du plus grand préfixe qui tient (taille croissante en n).
	lo, hi := 0, len(all)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		b, err := encode(mid)
		if err != nil {
			return nil, err
		}
		if len(b) <= maxResponseSize {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	out, err = encode(lo)
	if err != nil || len(out) <= maxResponseSize {
		return out, err
	}
	resp.Variables = nil
	resp.Error, resp.ErrorIndex = gosnmp.TooBig, 0
	return resp.MarshalMsg()
}

// selectPrinter choisit l'imprimante : communauté = slug, ou communauté
// générique → première imprimante par slug. Lecture pure, sans effet de bord.
func (a *Agent) selectPrinter(community string) (printer.Printer, bool) {
	if p, ok := a.printers.Get(community); ok {
		return p, true
	}
	if community == a.community {
		if all := a.printers.List(); len(all) > 0 {
			return all[0], true
		}
	}
	return printer.Printer{}, false
}

func toPDU(v Var) gosnmp.SnmpPDU {
	return gosnmp.SnmpPDU{Name: "." + v.OID, Type: v.Type, Value: v.Value}
}

func endOfMib(name string) gosnmp.SnmpPDU {
	return gosnmp.SnmpPDU{Name: name, Type: gosnmp.EndOfMibView}
}

// get répond à un GetRequest : noSuchObject (v2c) ou noSuchName (v1) si l'OID est absent.
func get(mib []Var, reqs []gosnmp.SnmpPDU, v1 bool) ([]gosnmp.SnmpPDU, gosnmp.SNMPError, uint8) {
	out := make([]gosnmp.SnmpPDU, 0, len(reqs))
	var errStatus gosnmp.SNMPError
	var errIndex uint8
	for i, r := range reqs {
		idx := sort.Search(len(mib), func(j int) bool { return compareOID(mib[j].OID, r.Name) >= 0 })
		if idx < len(mib) && compareOID(mib[idx].OID, r.Name) == 0 {
			out = append(out, toPDU(mib[idx]))
			continue
		}
		if v1 {
			if errStatus == gosnmp.NoError {
				errStatus, errIndex = gosnmp.NoSuchName, uint8(i+1) //nolint:gosec
			}
			out = append(out, gosnmp.SnmpPDU{Name: r.Name, Type: gosnmp.Null})
			continue
		}
		out = append(out, gosnmp.SnmpPDU{Name: r.Name, Type: gosnmp.NoSuchObject})
	}
	return out, errStatus, errIndex
}

// next renvoie la première variable dont l'OID suit strictement oid.
func next(mib []Var, oid string) (Var, bool) {
	idx := sort.Search(len(mib), func(j int) bool { return compareOID(mib[j].OID, oid) > 0 })
	if idx == len(mib) {
		return Var{}, false
	}
	return mib[idx], true
}

// getNext répond à un GetNextRequest : endOfMibView (v2c) ou noSuchName (v1) en fin de MIB.
func getNext(mib []Var, reqs []gosnmp.SnmpPDU, v1 bool) ([]gosnmp.SnmpPDU, gosnmp.SNMPError, uint8) {
	out := make([]gosnmp.SnmpPDU, 0, len(reqs))
	var errStatus gosnmp.SNMPError
	var errIndex uint8
	for i, r := range reqs {
		if v, ok := next(mib, r.Name); ok {
			out = append(out, toPDU(v))
			continue
		}
		if v1 {
			if errStatus == gosnmp.NoError {
				errStatus, errIndex = gosnmp.NoSuchName, uint8(i+1) //nolint:gosec
			}
			out = append(out, gosnmp.SnmpPDU{Name: r.Name, Type: gosnmp.Null})
			continue
		}
		out = append(out, endOfMib(r.Name))
	}
	return out, errStatus, errIndex
}

// getBulk répond à un GetBulkRequest (RFC 3416 §4.2.3) : les non-répéteurs
// sont traités comme un GetNext, les autres variables sont parcourues
// MaxRepetitions fois, plafonné à maxRepetitions (arrêt dès que toutes sont
// en fin de MIB).
func getBulk(mib []Var, req *gosnmp.SnmpPacket) []gosnmp.SnmpPDU {
	vars := req.Variables
	nr := min(int(req.NonRepeaters), len(vars))
	out, _, _ := getNext(mib, vars[:nr], false)

	cursors := make([]string, 0, len(vars)-nr)
	for _, r := range vars[nr:] {
		cursors = append(cursors, r.Name)
	}
	for range min(int(req.MaxRepetitions), maxRepetitions) {
		progressed := false
		for i, c := range cursors {
			v, ok := next(mib, c)
			if !ok {
				out = append(out, endOfMib(c))
				continue
			}
			progressed = true
			cursors[i] = v.OID
			out = append(out, toPDU(v))
		}
		if !progressed {
			break
		}
	}
	return out
}
