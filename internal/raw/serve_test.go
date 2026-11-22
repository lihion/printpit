package raw

import (
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// flakyListener renvoie une erreur transitoire au premier Accept.
type flakyListener struct {
	net.Listener
	calls atomic.Int32
}

func (f *flakyListener) Accept() (net.Conn, error) {
	if f.calls.Add(1) == 1 {
		return nil, &net.OpError{Op: "accept", Err: io.ErrNoProgress}
	}
	return f.Listener.Accept()
}

func TestServeSurvivesTransientAcceptError(t *testing.T) {
	real, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	fl := &flakyListener{Listener: real}
	m := NewManager(nil, nil, nil, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))

	got := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		m.serve(fl, func(c net.Conn) { _ = c.Close(); got <- struct{}{} })
		close(done)
	}()

	c, err := net.Dial("tcp", real.Addr().String())
	require.NoError(t, err)
	defer c.Close()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("connexion non acceptée après une erreur transitoire")
	}

	_ = real.Close() // net.ErrClosed : la boucle se termine
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serve ne s'arrête pas à la fermeture")
	}
}
