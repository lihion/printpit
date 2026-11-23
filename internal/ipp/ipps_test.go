package ipp

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/tlsmux"
)

// Panne offline sur IPPS (listener tlsmux) : le client voit une erreur de
// connexion et aucun travail n'est créé.
func TestFaultOfflineOverIPPS(t *testing.T) {
	e := newEnv(t)
	cfg, err := tlsmux.LoadOrCreate(t.TempDir(), "", "", "printpit")
	require.NoError(t, err)
	ln, err := tlsmux.Listen("127.0.0.1:0", cfg)
	require.NoError(t, err)
	srv := &http.Server{Handler: e.srv.Handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	e.setFault(t, printer.Fault{Type: printer.FaultOffline})
	hdr, err := printReq("ipps://h/ipp/print/bureau").EncodeBytes()
	require.NoError(t, err)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := c.Post("https://"+ln.Addr().String()+"/ipp/print/bureau", "application/ipp",
		io.MultiReader(bytes.NewReader(hdr), strings.NewReader(pdfBody)))
	if err == nil {
		resp.Body.Close()
	}
	require.Error(t, err)
	_, n, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	require.Zero(t, n)
}
