package tlsmux

import (
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func startMux(t *testing.T) string {
	t.Helper()
	cfg, err := LoadOrCreate(t.TempDir(), "", "", "printpit")
	require.NoError(t, err)
	ln, err := Listen("127.0.0.1:0", cfg)
	require.NoError(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			_, _ = w.Write([]byte("tls"))
			return
		}
		_, _ = w.Write([]byte("clair"))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func get(t *testing.T, url string) string {
	t.Helper()
	c := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	resp, err := c.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	b := make([]byte, 16)
	n, _ := resp.Body.Read(b)
	return string(b[:n])
}

func TestMuxPlainAndTLS(t *testing.T) {
	addr := startMux(t)
	assert.Equal(t, "clair", get(t, "http://"+addr+"/"))
	assert.Equal(t, "tls", get(t, "https://"+addr+"/"))
}

func TestMuxSlowFirstByteDoesNotBlockOthers(t *testing.T) {
	addr := startMux(t)
	mute, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	defer mute.Close()
	assert.Equal(t, "clair", get(t, "http://"+addr+"/"))
	assert.Equal(t, "tls", get(t, "https://"+addr+"/"))
}

func TestCertPersisted(t *testing.T) {
	dir := t.TempDir()
	a, err := LoadOrCreate(dir, "", "", "printpit")
	require.NoError(t, err)
	b, err := LoadOrCreate(dir, "", "", "printpit")
	require.NoError(t, err)
	assert.Equal(t, a.Certificates[0].Certificate[0], b.Certificates[0].Certificate[0])
	for _, f := range []string{"cert.pem", "key.pem"} {
		fi, err := os.Stat(filepath.Join(dir, "tls", f))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}
	fi, err := os.Stat(filepath.Join(dir, "tls"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
}

func TestCertProvidedAndHalfProvided(t *testing.T) {
	dir := t.TempDir()
	_, err := LoadOrCreate(dir, "", "", "h")
	require.NoError(t, err)
	c, k := filepath.Join(dir, "tls", "cert.pem"), filepath.Join(dir, "tls", "key.pem")
	_, err = LoadOrCreate(t.TempDir(), c, k, "h")
	require.NoError(t, err)
	_, err = LoadOrCreate(t.TempDir(), c, "", "h")
	require.Error(t, err)
	_, err = LoadOrCreate(t.TempDir(), "/nope", "/nope", "h")
	require.Error(t, err)
}

func TestCertSAN(t *testing.T) {
	cfg, err := LoadOrCreate(t.TempDir(), "", "", "printpit")
	require.NoError(t, err)
	leaf := cfg.Certificates[0]
	x, err := parse(leaf.Certificate[0])
	require.NoError(t, err)
	assert.Contains(t, x.DNSNames, "printpit")
	assert.Contains(t, x.DNSNames, "printpit.local")
	assert.Contains(t, x.DNSNames, "localhost")
	assert.True(t, x.NotAfter.After(time.Now().AddDate(9, 0, 0)))
}

// flakyListener échoue n fois à l'acceptation puis délègue au vrai listener.
type flakyListener struct {
	net.Listener
	mu    sync.Mutex
	fails int
}

func (f *flakyListener) Accept() (net.Conn, error) {
	f.mu.Lock()
	if f.fails > 0 {
		f.fails--
		f.mu.Unlock()
		return nil, errors.New("accept: too many open files")
	}
	f.mu.Unlock()
	return f.Listener.Accept()
}

func TestAcceptErrorsDoNotCloseListener(t *testing.T) {
	cfg, err := LoadOrCreate(t.TempDir(), "", "", "printpit")
	require.NoError(t, err)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	l := wrap(&flakyListener{Listener: raw, fails: 3}, cfg)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("clair"))
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	// 3 échecs (5+10+20 ms) puis le listener sert toujours.
	assert.Equal(t, "clair", get(t, "http://"+raw.Addr().String()))
}

func TestGeneratedCertIncludesExtraNames(t *testing.T) {
	dir := t.TempDir()
	_, err := LoadOrCreate(dir, "", "", "hote", "printpit.local")
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(dir, "tls", "cert.pem"))
	require.NoError(t, err)
	blk, _ := pem.Decode(b)
	crt, err := parse(blk.Bytes)
	require.NoError(t, err)
	assert.Contains(t, crt.DNSNames, "printpit.local")
}

func TestAutoCertRegeneratedWhenNameMissing(t *testing.T) {
	dir := t.TempDir()
	_, err := LoadOrCreate(dir, "", "", "hote")
	require.NoError(t, err)
	read := func() []string {
		b, err := os.ReadFile(filepath.Join(dir, "tls", "cert.pem"))
		require.NoError(t, err)
		blk, _ := pem.Decode(b)
		crt, err := parse(blk.Bytes)
		require.NoError(t, err)
		return crt.DNSNames
	}
	require.NotContains(t, read(), "printpit.local")
	_, err = LoadOrCreate(dir, "", "", "hote", "printpit.local")
	require.NoError(t, err)
	require.Contains(t, read(), "printpit.local")
	require.Contains(t, read(), "hote.local")
}
