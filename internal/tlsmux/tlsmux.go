// Package tlsmux fournit un listener qui sépare TLS et clair sur un même port.
package tlsmux

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"
)

// peekTimeout borne l'attente du premier octet d'un client.
const peekTimeout = 5 * time.Second

// Bornes du délai avant nouvel essai après une erreur d'acceptation.
const (
	minBackoff = 5 * time.Millisecond
	maxBackoff = time.Second
)

// tlsRecordHandshake est le premier octet d'un ClientHello TLS.
const tlsRecordHandshake = 0x16

// ErrClosed est renvoyée par Accept après Close.
var ErrClosed = errors.New("tlsmux : listener fermé")

type listener struct {
	net.Listener
	cfg *tls.Config
	out chan net.Conn

	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

// Listen écoute sur addr ; Accept renvoie une *tls.Conn quand le premier octet
// vaut 0x16, sinon la connexion en clair. Le premier octet est lu dans une
// goroutine par connexion : un client muet ne bloque jamais Accept.
func Listen(addr string, cfg *tls.Config) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return wrap(ln, cfg), nil
}

// wrap démarre la boucle d'acceptation sur un listener existant.
func wrap(ln net.Listener, cfg *tls.Config) *listener {
	l := &listener{Listener: ln, cfg: cfg, out: make(chan net.Conn), done: make(chan struct{})}
	go l.loop()
	return l
}

// loop accepte les connexions. Toute erreur autre que la fermeture (EMFILE,
// ECONNABORTED…) est supposée transitoire : nouvel essai après un délai
// croissant (5 ms à 1 s) plutôt que de fermer le listener.
func (l *listener) loop() {
	backoff := minBackoff
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			select {
			case <-l.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				_ = l.Close()
				return
			}
			select {
			case <-time.After(backoff):
			case <-l.done:
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		backoff = minBackoff
		go l.classify(c)
	}
}

// classify lit le premier octet puis transmet la connexion à Accept.
func (l *listener) classify(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(peekTimeout))
	var b [1]byte
	if _, err := c.Read(b[:]); err != nil {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var conn net.Conn = &prefixConn{Conn: c, first: b[0], pending: true}
	if b[0] == tlsRecordHandshake {
		conn = tls.Server(conn, l.cfg)
	}
	select {
	case l.out <- conn:
	case <-l.done:
		_ = conn.Close()
	}
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.out:
		return c, nil
	case <-l.done:
		return nil, ErrClosed
	}
}

func (l *listener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	close(l.done)
	l.mu.Unlock()
	return l.Listener.Close()
}

// prefixConn rejoue l'octet déjà lu et laisse accéder à SetLinger de la
// connexion TCP sous-jacente (panne « offline » de la couche IPP).
type prefixConn struct {
	net.Conn
	first   byte
	pending bool
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if c.pending && len(p) > 0 {
		c.pending = false
		p[0] = c.first
		return 1, nil
	}
	return c.Conn.Read(p)
}

// SetLinger délègue à la connexion sous-jacente si elle le permet.
func (c *prefixConn) SetLinger(sec int) error {
	if lc, ok := c.Conn.(interface{ SetLinger(int) error }); ok {
		return lc.SetLinger(sec)
	}
	return nil
}
