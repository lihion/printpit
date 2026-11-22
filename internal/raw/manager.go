// Package raw émule les ports d'impression Raw 9100 (JetDirect) : un listener TCP
// par imprimante activée, qui capture les octets reçus sous forme de travaux.
package raw

import (
	"context"
	"errors"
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
	// responder répond aux requêtes d'état (NewStatusResponder) ; nil = aucune réponse écrite.
	responder StatusResponder

	mu        sync.Mutex
	listeners map[string]*listener
	errs      map[string]string
	queries   map[string]*atomic.Int64

	wg  sync.WaitGroup
	ctx context.Context

	// conns : connexions actives, pour les interrompre à l'arrêt.
	connMu   sync.Mutex
	conns    map[net.Conn]struct{}
	stopping bool
	// stopAt : échéance de lecture absolue fixée à l'arrêt (laisse le temps de
	// vider les octets déjà reçus sans permettre à un client bavard de prolonger l'arrêt).
	stopAt time.Time
}

// shutdownGrace est le délai laissé aux lectures en cours, à l'arrêt, pour
// consommer ce qui est déjà dans le tampon noyau (variable : abaissée par les tests).
var shutdownGrace = 100 * time.Millisecond

// readDeadline retourne l'échéance de la prochaine lecture : le délai
// d'inactivité, ramené à l'échéance d'arrêt une fois l'arrêt demandé.
func (m *Manager) readDeadline() time.Time {
	d := time.Now().Add(m.idle)
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if m.stopping && m.stopAt.Before(d) {
		d = m.stopAt
	}
	return d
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
		conns:     map[net.Conn]struct{}{},
		responder: NewStatusResponder(),
	}
}

// Run applique l'état courant puis suit les événements d'imprimantes jusqu'à
// l'annulation de ctx ; à la sortie, ferme les listeners et attend les connexions en cours.
func (m *Manager) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	m.ctx = ctx
	events, cancel := m.bus.Subscribe(64)
	defer cancel()

	m.reconcile()
	for {
		select {
		case <-ctx.Done():
			m.shutdown(stop)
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

// shutdown ferme les listeners puis force la fin des lectures en cours (comme
// un délai d'inactivité, après une brève grâce : les octets déjà reçus sont tout de même capturés)
// et attend la fin des connexions.
func (m *Manager) shutdown(stop context.CancelFunc) {
	stop()
	m.closeAll()
	m.connMu.Lock()
	m.stopping = true
	m.stopAt = time.Now().Add(shutdownGrace)
	for c := range m.conns {
		_ = c.SetReadDeadline(m.stopAt)
	}
	m.connMu.Unlock()
	m.wg.Wait()
}

// track enregistre une connexion active ; à l'arrêt, elle est aussitôt interrompue.
func (m *Manager) track(c net.Conn) {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	m.conns[c] = struct{}{}
	if m.stopping {
		_ = c.SetReadDeadline(m.stopAt)
	}
}

func (m *Manager) untrack(c net.Conn) {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	delete(m.conns, c)
}

// serve accepte les connexions jusqu'à la fermeture du listener. Une erreur
// transitoire (EMFILE, ECONNABORTED…) est journalisée puis réessayée avec un
// délai croissant (5 ms à 1 s) ; seule la fermeture du listener termine la boucle.
func (m *Manager) serve(ln net.Listener, onConn func(net.Conn)) {
	backoff := 5 * time.Millisecond
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			m.logger.Warn("accept Raw en échec, nouvel essai", "err", err, "delai", backoff)
			time.Sleep(backoff)
			backoff = min(backoff*2, time.Second)
			continue
		}
		backoff = 5 * time.Millisecond
		onConn(conn)
	}
}

// accept boucle sur les connexions entrantes d'un listener d'imprimante.
func (m *Manager) accept(slug string, l *listener) {
	defer m.wg.Done()
	m.serve(l.ln, func(conn net.Conn) {
		m.track(conn)
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			defer m.untrack(conn)
			defer conn.Close()
			m.handle(slug, conn)
		}()
	})
}
