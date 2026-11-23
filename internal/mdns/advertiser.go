package mdns

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/printer"
)

// reconcileInterval est la période de réconciliation de secours (en plus des événements).
const reconcileInterval = 30 * time.Second

// Types de service DNS-SD (avec sous-types) annoncés par imprimante.
const (
	svcIPP   = "_ipp._tcp,_universal,_print"
	svcIPPS  = "_ipps._tcp,_universal,_print"
	svcRaw   = "_pdl-datastream._tcp"
	svcPrint = "_printer._tcp"
)

// Handle est une annonce active ; Shutdown la retire (paquets d'adieu).
type Handle interface{ Shutdown() }

// Registrar publie une annonce DNS-SD (zeroconf derrière, un faux en test).
type Registrar interface {
	Register(instance, service string, port int, txt []string) (Handle, error)
}

// StatusReporter (facultatif pour un Registrar) donne l'état réel de son
// socket : l'annonceur ne se déclare à l'écoute qu'une fois le socket ouvert.
type StatusReporter interface {
	Status() (listening bool, errMsg string)
}

// Ports donne les ports des services partagés ; 0 = service désactivé.
type Ports struct{ IPP, LPD int }

// announcement est une annonce voulue pour une imprimante.
type announcement struct {
	Instance string
	Service  string
	Port     int
	TXT      []string
}

// key identifie le contenu d'une annonce : un changement force retrait puis réannonce.
func (a announcement) key() string {
	return a.Instance + "\x00" + a.Service + "\x00" + strconv.Itoa(a.Port) + "\x00" + strings.Join(a.TXT, "\x00")
}

// announced est l'état annoncé d'une imprimante (clé : slug).
type announced struct {
	keys    []string
	handles []Handle
}

// Advertiser annonce les imprimantes par mDNS et suit leurs changements.
type Advertiser struct {
	printers *printer.Service
	bus      *events.Bus
	reg      Registrar
	ports    Ports
	adminURL string
	logger   *slog.Logger

	// OnStatus (optionnel) reçoit l'état du répondeur après chaque réconciliation :
	// listening vrai quand tout est annoncé et le socket ouvert (StatusReporter),
	// errMsg non vide au dernier échec.
	OnStatus func(listening bool, errMsg string)

	mu    sync.Mutex
	state map[string]*announced
}

// NewAdvertiser crée un annonceur ; adminURL est l'URL de base de l'IHM.
func NewAdvertiser(printers *printer.Service, bus *events.Bus, reg Registrar, ports Ports, adminURL string, logger *slog.Logger) *Advertiser {
	if logger == nil {
		logger = slog.Default()
	}
	return &Advertiser{
		printers: printers,
		bus:      bus,
		reg:      reg,
		ports:    ports,
		adminURL: adminURL,
		logger:   logger,
		state:    map[string]*announced{},
	}
}

// Run réconcilie au démarrage, à chaque événement printer.* et toutes les 30 s ;
// à l'arrêt de ctx, retire toutes les annonces.
func (a *Advertiser) Run(ctx context.Context) error {
	evs, cancel := a.bus.Subscribe(64)
	defer cancel()
	defer a.shutdownAll()

	a.reconcile()
	t := time.NewTicker(reconcileInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			a.reconcile()
		case e, ok := <-evs:
			if !ok {
				return nil
			}
			if strings.HasPrefix(e.Type, "printer.") {
				a.reconcile()
			}
		}
	}
}

// wanted indique si l'imprimante doit être annoncée (une panne offline
// permanente la retire ; offline « once » la garde).
func wanted(p printer.Printer) bool {
	if !p.MDNS {
		return false
	}
	return p.Fault == nil || p.Fault.Type != printer.FaultOffline || p.Fault.Once
}

// instanceNames attribue un nom d'instance unique à chaque imprimante (ordre
// des slugs : le premier garde le nom, les suivants prennent « (2) », « (3) »…).
func instanceNames(ps []printer.Printer) map[string]string {
	sorted := slices.Clone(ps)
	slices.SortFunc(sorted, func(x, y printer.Printer) int { return strings.Compare(x.Slug, y.Slug) })
	used := map[string]bool{}
	out := make(map[string]string, len(sorted))
	for _, p := range sorted {
		// Un label DNS tient en 63 octets : on tronque avant d'ajouter le suffixe.
		name := truncateUTF8(p.Name, 63)
		for n := 2; used[name]; n++ {
			suffix := fmt.Sprintf(" (%d)", n)
			name = truncateUTF8(p.Name, 63-len(suffix)) + suffix
		}
		used[name] = true
		out[p.Slug] = name
	}
	return out
}

// announcements calcule les annonces voulues pour une imprimante.
func (a *Advertiser) announcements(p printer.Printer, instance string) []announcement {
	var out []announcement
	if p.IPP.Enabled && a.ports.IPP > 0 {
		out = append(out,
			announcement{instance, svcIPP, a.ports.IPP, IPPTXT(p, a.adminURL, false)},
			announcement{instance, svcIPPS, a.ports.IPP, IPPTXT(p, a.adminURL, true)},
		)
	}
	if p.Raw.Enabled && p.Raw.Port > 0 {
		out = append(out, announcement{instance, svcRaw, p.Raw.Port, []string{"txtvers=1"}})
	}
	if p.LPD.Enabled && a.ports.LPD > 0 {
		out = append(out, announcement{instance, svcPrint, a.ports.LPD, []string{"rp=" + p.Slug}})
	}
	return out
}

// reconcile aligne les annonces sur l'état courant des imprimantes.
func (a *Advertiser) reconcile() {
	a.mu.Lock()
	defer a.mu.Unlock()

	var active []printer.Printer
	for _, p := range a.printers.List() {
		if wanted(p) {
			active = append(active, p)
		}
	}
	names := instanceNames(active)
	want := make(map[string][]announcement, len(active))
	for _, p := range active {
		if anns := a.announcements(p, names[p.Slug]); len(anns) > 0 {
			want[p.Slug] = anns
		}
	}

	for slug, st := range a.state {
		if _, ok := want[slug]; !ok {
			shutdown(st)
			delete(a.state, slug)
		}
	}

	var lastErr string
	for slug, anns := range want {
		keys := make([]string, len(anns))
		for i, an := range anns {
			keys[i] = an.key()
		}
		if st, ok := a.state[slug]; ok {
			if slices.Equal(st.keys, keys) {
				continue
			}
			shutdown(st)
			delete(a.state, slug)
		}
		st := &announced{keys: keys}
		failed := false
		for _, an := range anns {
			h, err := a.reg.Register(an.Instance, an.Service, an.Port, an.TXT)
			if err != nil {
				lastErr = fmt.Sprintf("annonce %s de %q : %v", an.Service, an.Instance, err)
				a.logger.Warn("annonce mDNS impossible", "slug", slug, "service", an.Service, "err", err)
				failed = true
				break
			}
			st.handles = append(st.handles, h)
		}
		if failed {
			// Rien n'est gardé : l'imprimante sera réannoncée en entier à la prochaine réconciliation.
			shutdown(st)
			continue
		}
		a.state[slug] = st
	}
	if a.OnStatus != nil {
		listening, errMsg := lastErr == "", lastErr
		if sr, ok := a.reg.(StatusReporter); ok && lastErr == "" {
			listening, errMsg = sr.Status()
		}
		a.OnStatus(listening, errMsg)
	}
}

func shutdown(st *announced) {
	for _, h := range st.handles {
		h.Shutdown()
	}
}

// shutdownAll retire toutes les annonces (paquets d'adieu).
func (a *Advertiser) shutdownAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for slug, st := range a.state {
		shutdown(st)
		delete(a.state, slug)
	}
}
