package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenPrinting/goipp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/config"
)

// startApp lance run() avec un profil office-a4 « bureau » (IPP actif, RAW coupé).
func startApp(t *testing.T, ippAddr string) (base string, stop func()) {
	t.Helper()
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "printers.yaml")
	yaml := "printers:\n  - slug: bureau\n    preset: office-a4\n    raw: {enabled: false}\n"
	require.NoError(t, os.WriteFile(yamlPath, []byte(yaml), 0o600))
	cfg := config.Config{
		DataDir:        filepath.Join(dir, "data"),
		UIAddr:         "127.0.0.1:0",
		IPPAddr:        ippAddr,
		Hostname:       "printpit",
		ConfigFile:     yamlPath,
		RawIdleTimeout: 300 * time.Millisecond,
		MaxJobs:        100,
		MaxJobSize:     1 << 20,
	}
	ctx, cancel := context.WithCancel(context.Background())
	readyCh := make(chan string, 1)
	done := make(chan error, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { done <- run(ctx, cfg, logger, func(a string) { readyCh <- a }) }()
	select {
	case a := <-readyCh:
		base = "http://" + a
	case err := <-done:
		cancel()
		t.Fatalf("run terminé prématurément : %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("serveur non prêt")
	}
	stop = func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(8 * time.Second):
			t.Error("arrêt trop long")
		}
	}
	return base, stop
}

func printJob(t *testing.T, client *http.Client, scheme, addr string) {
	t.Helper()
	uri := fmt.Sprintf("%s://%s/ipp/print/bureau", scheme, addr)
	m := goipp.NewRequest(goipp.MakeVersion(2, 0), goipp.OpPrintJob, 1)
	m.Operation.Add(goipp.MakeAttribute("attributes-charset", goipp.TagCharset, goipp.String("utf-8")))
	m.Operation.Add(goipp.MakeAttribute("attributes-natural-language", goipp.TagLanguage, goipp.String("fr")))
	m.Operation.Add(goipp.MakeAttribute("printer-uri", goipp.TagURI, goipp.String(uri)))
	m.Operation.Add(goipp.MakeAttribute("document-format", goipp.TagMimeType, goipp.String("application/pdf")))
	hdr, err := m.EncodeBytes()
	require.NoError(t, err)
	httpScheme := map[string]string{"ipp": "http", "ipps": "https"}[scheme]
	body := append(hdr, []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")...)
	resp, err := client.Post(httpScheme+"://"+addr+"/ipp/print/bureau", "application/ipp", bytes.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var out goipp.Message
	require.NoError(t, out.DecodeBytes(data))
	require.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
}

func TestEndToEndIPP(t *testing.T) {
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	base, stop := startApp(t, addr)
	defer stop()

	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	printJob(t, client, "ipp", addr)
	printJob(t, client, "ipps", addr)

	resp, err := http.Get(base + "/api/v1/jobs")
	require.NoError(t, err)
	defer resp.Body.Close()
	var list struct {
		Items []struct {
			Protocol string `json:"protocol"`
		} `json:"jobs"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&list))
	var protos []string
	for _, j := range list.Items {
		protos = append(protos, j.Protocol)
	}
	assert.ElementsMatch(t, []string{"ipp", "ipps"}, protos)

	st := servicesOf(t, base)
	assert.True(t, st["ipp"]["listening"].(bool))
}

func servicesOf(t *testing.T, base string) map[string]map[string]any {
	t.Helper()
	resp, err := http.Get(base + "/api/v1/services")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out map[string]map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return out
}

func TestIPPPortBusyDoesNotStopOthers(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer busy.Close()
	base, stop := startApp(t, busy.Addr().String())
	defer stop()

	st := servicesOf(t, base)
	assert.Equal(t, true, st["ipp"]["enabled"])
	assert.Equal(t, false, st["ipp"]["listening"])
	assert.NotEmpty(t, st["ipp"]["error"])

	resp, err := http.Get(base + "/api/v1/printers")
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestIPPDisabledWhenAddrEmpty(t *testing.T) {
	base, stop := startApp(t, "")
	defer stop()
	st := servicesOf(t, base)
	assert.Equal(t, false, st["ipp"]["enabled"])
}
