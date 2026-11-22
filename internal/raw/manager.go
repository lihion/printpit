// Package raw émule les ports d'impression Raw 9100 (JetDirect) : un listener TCP
// par imprimante activée, qui capture les octets reçus sous forme de travaux.
package raw

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

// ListenerStatus décrit l'état du listener d'une imprimante.
type ListenerStatus struct {
	Listening     bool   `json:"listening"`
	Addr          string `json:"addr,omitempty"`
	Error         string `json:"error,omitempty"`
	StatusQueries int64  `json:"statusQueries"`
}

// ConnState est l'état par connexion : derniers octets (requête coupée entre
// deux lectures) et mode ASB actif.
type ConnState struct {
	tail []byte
	asb  bool
}

// StatusResponder répond aux requêtes d'état (ZPL, ESC/POS) reçues sur la connexion.
type StatusResponder interface {
	// Respond retourne les octets à renvoyer au client (nil = rien).
	Respond(p printer.Printer, st *ConnState, chunk []byte) []byte
}

// listener est un port ouvert pour une imprimante.
type listener struct {
	ln   net.Listener
	port int
}

// Manager gère les listeners Raw de toutes les imprimantes.
type Manager struct {
	printers *printer.Service
	jobs     *job.Service
	bus      *events.Bus
	idle     time.Duration
	logger   *slog.Logger
	// responder répond aux requêtes d'état ; nil = aucune réponse écrite.
	responder StatusResponder

	mu        sync.Mutex
	listeners map[string]*listener
	errs      map[string]string
	queries   map[string]*atomic.Int64

	wg  sync.WaitGroup
	ctx context.Context
}

// NewManager crée un gestionnaire ; idle est le délai sans octet qui termine un travail.
func NewManager(printers *printer.Service, jobs *job.Service, bus *events.Bus, idle time.Duration, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		printers:  printers,
		jobs:      jobs,
		bus:       bus,
		idle:      idle,
		logger:    logger,
		listeners: map[string]*listener{},
		errs:      map[string]string{},
		queries:   map[string]*atomic.Int64{},
	}
}

// Run applique l'état courant puis suit les événements d'imprimantes jusqu'à
// l'annulation de ctx ; à la sortie, ferme les listeners et attend les connexions en cours.
func (m *Manager) Run(ctx context.Context) error {
	m.ctx = ctx
	events, cancel := m.bus.Subscribe(64)
	defer cancel()

	m.reconcile()
	for {
		select {
		case <-ctx.Done():
			m.closeAll()
			m.wg.Wait()
			return nil
		case e, ok := <-events:
			if !ok {
				m.closeAll()
				m.wg.Wait()
				return nil
			}
			if strings.HasPrefix(e.Type, "printer.") {
				m.reconcile()
			}
		}
	}
}

// Status retourne l'état du listener d'une imprimante.
func (m *Manager) Status(slug string) ListenerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := ListenerStatus{Error: m.errs[slug]}
	if l, ok := m.listeners[slug]; ok {
		st.Listening = true
		st.Addr = l.ln.Addr().String()
	}
	if c, ok := m.queries[slug]; ok {
		st.StatusQueries = c.Load()
	}
	return st
}

// counter retourne (en le créant) le compteur de requêtes d'état d'une imprimante.
func (m *Manager) counter(slug string) *atomic.Int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.queries[slug]
	if !ok {
		c = &atomic.Int64{}
		m.queries[slug] = c
	}
	return c
}

// wantsListener indique si l'imprimante doit avoir un listener ouvert
// (une panne offline permanente le ferme ; offline « once » le garde).
func wantsListener(p printer.Printer) bool {
	if !p.Raw.Enabled {
		return false
	}
	return p.Fault == nil || p.Fault.Type != printer.FaultOffline || p.Fault.Once
}

// reconcile aligne les listeners sur l'état courant des imprimantes.
func (m *Manager) reconcile() {
	wanted := map[string]printer.Printer{}
	for _, p := range m.printers.List() {
		if wantsListener(p) {
			wanted[p.Slug] = p
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	for slug, l := range m.listeners {
		if p, ok := wanted[slug]; !ok || p.Raw.Port != l.port {
			_ = l.ln.Close()
			delete(m.listeners, slug)
		}
	}
	for slug := range m.errs {
		if _, ok := wanted[slug]; !ok {
			delete(m.errs, slug)
		}
	}
	for slug, p := range wanted {
		if _, ok := m.listeners[slug]; ok {
			continue
		}
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(p.Raw.Port))
		if err != nil {
			m.errs[slug] = fmt.Sprintf("écoute impossible sur le port %d : %v", p.Raw.Port, err)
			m.logger.Warn("listener Raw indisponible", "slug", slug, "port", p.Raw.Port, "err", err)
			continue
		}
		delete(m.errs, slug)
		l := &listener{ln: ln, port: p.Raw.Port}
		m.listeners[slug] = l
		m.wg.Add(1)
		go m.accept(slug, l)
	}
}

// closeAll ferme tous les listeners.
func (m *Manager) closeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for slug, l := range m.listeners {
		_ = l.ln.Close()
		delete(m.listeners, slug)
	}
}

// accept boucle sur les connexions entrantes jusqu'à la fermeture du listener.
func (m *Manager) accept(slug string, l *listener) {
	defer m.wg.Done()
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			return
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			defer conn.Close()
			m.handle(slug, conn)
		}()
	}
}
