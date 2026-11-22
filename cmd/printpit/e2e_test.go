package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/config"
)

// freePort réserve puis libère un port TCP local.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestEndToEnd(t *testing.T) {
	dir := t.TempDir()
	rawPort := freePort(t)
	yamlPath := filepath.Join(dir, "printers.yaml")
	yaml := fmt.Sprintf("printers:\n  - slug: zebra\n    preset: zebra-zd421-203\n    raw: {enabled: true, port: %d}\n", rawPort)
	require.NoError(t, os.WriteFile(yamlPath, []byte(yaml), 0o600))

	cfg := config.Config{
		DataDir:        filepath.Join(dir, "data"),
		UIAddr:         "127.0.0.1:0",
		ConfigFile:     yamlPath,
		RawIdleTimeout: 300 * time.Millisecond,
		MaxJobs:        100,
		MaxJobSize:     1 << 20,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readyCh := make(chan string, 1)
	done := make(chan error, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { done <- run(ctx, cfg, logger, func(a string) { readyCh <- a }) }()

	var base string
	select {
	case a := <-readyCh:
		base = "http://" + a
	case err := <-done:
		t.Fatalf("run terminé prématurément : %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("serveur non prêt")
	}

	// Le listener RAW démarre de façon asynchrone : on réessaie la connexion.
	var conn net.Conn
	require.Eventually(t, func() bool {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", rawPort))
		if err != nil {
			return false
		}
		conn = c
		return true
	}, 3*time.Second, 50*time.Millisecond)
	_, err := conn.Write([]byte("~HS"))
	require.NoError(t, err)
	r := bufio.NewReader(conn)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	first, err := r.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, byte(0x02), first[0])
	for range 2 {
		_, err := r.ReadString('\n')
		require.NoError(t, err)
	}
	conn.Close()

	t0 := time.Now().Add(-time.Second)
	conn, err = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", rawPort))
	require.NoError(t, err)
	_, err = conn.Write([]byte("^XA^FDtest^FS^XZ"))
	require.NoError(t, err)
	conn.Close()

	q := url.Values{"printer": {"zebra"}, "since": {t0.Format(time.RFC3339Nano)}, "timeout": {"5s"}}
	resp, err := http.Get(base + "/api/v1/jobs/wait?" + q.Encode())
	require.NoError(t, err)
	var j struct {
		Language string `json:"language"`
		Pages    int    `json:"pages"`
	}
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&j))
	resp.Body.Close()
	assert.Equal(t, "zpl", j.Language)
	assert.Equal(t, 1, j.Pages)

	resp, err = http.Get(base + "/api/v1/printers")
	require.NoError(t, err)
	var ps []struct {
		Slug   string `json:"slug"`
		Origin string `json:"origin"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ps))
	resp.Body.Close()
	require.Len(t, ps, 1)
	assert.Equal(t, "config", ps[0].Origin)

	// Un flux SSE ouvert ne doit pas bloquer l'arrêt.
	sse, err := http.Get(base + "/api/v1/events")
	require.NoError(t, err)
	defer sse.Body.Close()

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("arrêt trop long")
	}
}
