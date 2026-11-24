package ipp

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OpenPrinting/goipp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
)

type testEnv struct {
	url      string
	printers *printer.Service
	jobs     *job.Service
	bus      *events.Bus
	srv      *Server
	dataDir  string
}

const pdfBody = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"

// newEnv démarre un serveur IPP de test avec l'imprimante « bureau » (preset office-a4).
func newEnv(t *testing.T) *testEnv { return newEnvMax(t, 64<<20) }

// newEnvMax fixe la taille maximale d'un travail (service et serveur IPP).
func newEnvMax(t *testing.T, maxSize int64) *testEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	printers := printer.NewService(st, bus)
	require.NoError(t, printers.Load(ctx))
	p := preset(t, "office-a4")
	p.Slug = "bureau"
	p.Raw.Enabled = false
	p.IPP.Enabled = true
	_, err = printers.Create(ctx, p)
	require.NoError(t, err)
	jobs := job.NewService(st, printers, bus, maxSize, time.Now)

	dataDir := t.TempDir()
	srv := NewServer(printers, jobs, dataDir, maxSize, "printpit.local", 8631, slog.New(slog.DiscardHandler))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{url: ts.URL, printers: printers, jobs: jobs, bus: bus, srv: srv, dataDir: dataDir}
}

func (e *testEnv) printerURL(slug string) string { return e.url + "/ipp/print/" + slug }

func (e *testEnv) setFault(t *testing.T, f printer.Fault) {
	t.Helper()
	_, err := e.printers.SetFault(context.Background(), "bureau", f)
	require.NoError(t, err)
}

func newReq(op goipp.Op, uri string) *goipp.Message {
	m := goipp.NewRequest(goipp.MakeVersion(2, 0), op, 42)
	m.Operation.Add(goipp.MakeAttribute("attributes-charset", goipp.TagCharset, goipp.String("utf-8")))
	m.Operation.Add(goipp.MakeAttribute("attributes-natural-language", goipp.TagLanguage, goipp.String("fr")))
	m.Operation.Add(goipp.MakeAttribute("printer-uri", goipp.TagURI, goipp.String(uri)))
	return m
}

func printReq(uri string) *goipp.Message {
	m := newReq(goipp.OpPrintJob, uri)
	m.Operation.Add(goipp.MakeAttribute("requesting-user-name", goipp.TagName, goipp.String("alice")))
	m.Operation.Add(goipp.MakeAttribute("job-name", goipp.TagName, goipp.String("Rapport")))
	m.Operation.Add(goipp.MakeAttribute("document-format", goipp.TagMimeType, goipp.String("application/pdf")))
	m.Job.Add(goipp.MakeAttribute("copies", goipp.TagInteger, goipp.Integer(2)))
	m.Job.Add(goipp.MakeAttribute("sides", goipp.TagKeyword, goipp.String("two-sided-long-edge")))
	return m
}

// send poste le message suivi du corps du document et décode la réponse.
func send(t *testing.T, url string, m *goipp.Message, doc io.Reader) (*http.Response, *goipp.Message) {
	t.Helper()
	hdr, err := m.EncodeBytes()
	require.NoError(t, err)
	var body io.Reader = bytes.NewReader(hdr)
	if doc != nil {
		body = io.MultiReader(body, doc)
	}
	resp, err := http.Post(url, "application/ipp", body)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}
	var out goipp.Message
	require.NoError(t, out.DecodeBytes(data))
	return resp, &out
}

func opAttr(attrs goipp.Attributes, name string) string {
	if a := find(attrs, name); a != nil && len(a.Values) > 0 {
		return a.Values[0].V.String()
	}
	return ""
}

func onlyJob(t *testing.T, e *testEnv) job.Job {
	t.Helper()
	list, n, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	return list[0]
}

func TestPrintJobCaptured(t *testing.T) {
	e := newEnv(t)
	resp, out := send(t, e.printerURL("bureau"), printReq("ipp://localhost:631/ipp/print/bureau"), strings.NewReader(pdfBody))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, uint32(42), out.RequestID)
	assert.Equal(t, goipp.MakeVersion(2, 0), out.Version)
	assert.Equal(t, "utf-8", opAttr(out.Operation, "attributes-charset"))
	assert.Equal(t, "fr", opAttr(out.Operation, "attributes-natural-language"))
	assert.Equal(t, "1", opAttr(out.Job, "job-id"))
	assert.Equal(t, "9", opAttr(out.Job, "job-state"))
	assert.Equal(t, "job-completed-successfully", opAttr(out.Job, "job-state-reasons"))
	assert.True(t, strings.HasSuffix(opAttr(out.Job, "job-uri"), "/ipp/print/bureau/1"), opAttr(out.Job, "job-uri"))
	assert.True(t, strings.HasPrefix(opAttr(out.Job, "job-uri"), "ipp://127.0.0.1:"), opAttr(out.Job, "job-uri"))

	j := onlyJob(t, e)
	assert.Equal(t, "ipp", j.Protocol)
	assert.Equal(t, int64(1), j.Number)
	assert.Equal(t, printer.LangPDF, j.Language)
	assert.Equal(t, "application/pdf", j.DeclaredFormat)
	assert.Equal(t, "127.0.0.1", j.ClientAddr)
	assert.Equal(t, int64(len(pdfBody)), j.Size)
	assert.Equal(t, "Rapport", j.Attributes["job-name"])
	assert.Equal(t, "alice", j.Attributes["requesting-user-name"])
	assert.Equal(t, "2", j.Attributes["copies"])
	assert.Equal(t, "two-sided-long-edge", j.Attributes["sides"])
	assert.Equal(t, "application/pdf", j.Attributes["document-format"])
}

func TestPrintJobDefaultName(t *testing.T) {
	e := newEnv(t)
	m := newReq(goipp.OpPrintJob, "ipp://h/ipp/print/bureau")
	m.Operation.Add(goipp.MakeAttribute("document-name", goipp.TagName, goipp.String("facture.pdf")))
	_, out := send(t, e.printerURL("bureau"), m, strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.Equal(t, "facture.pdf", onlyJob(t, e).Attributes["job-name"])

	e2 := newEnv(t)
	_, out = send(t, e2.printerURL("bureau"), newReq(goipp.OpPrintJob, "ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.Equal(t, "Sans titre", onlyJob(t, e2).Attributes["job-name"])
}

func TestPrintJobChunked(t *testing.T) {
	e := newEnv(t)
	// Serveur intermédiaire qui relève l'encodage de transfert vu côté serveur.
	var seen []string
	h := e.srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.TransferEncoding
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
	doc := make([]byte, 3<<20)
	_, err := rand.Read(doc)
	require.NoError(t, err)
	hdr, err := printReq("ipp://h/ipp/print/bureau").EncodeBytes()
	require.NoError(t, err)
	// Un io.Pipe n'a pas de taille connue : le client envoie en chunked.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(hdr)
		for off := 0; off < len(doc); off += 64 << 10 {
			_, _ = pw.Write(doc[off:min(off+64<<10, len(doc))])
		}
		_ = pw.Close()
	}()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/ipp/print/bureau", pr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/ipp")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, []string{"chunked"}, seen)

	j := onlyJob(t, e)
	rc, err := e.jobs.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(doc, got), "octets différents (%d reçus)", len(got))
}

func TestPrintJobGzip(t *testing.T) {
	e := newEnv(t)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(pdfBody))
	require.NoError(t, w.Close())
	m := printReq("ipp://h/ipp/print/bureau")
	m.Operation.Add(goipp.MakeAttribute("compression", goipp.TagKeyword, goipp.String("gzip")))
	_, out := send(t, e.printerURL("bureau"), m, &gz)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, int64(len(pdfBody)), j.Size)
	assert.Equal(t, printer.LangPDF, j.Language)
}

func TestValidateJob(t *testing.T) {
	e := newEnv(t)
	_, out := send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), nil)
	require.NotNil(t, out)
	m := newReq(goipp.OpValidateJob, "ipp://h/ipp/print/bureau")
	_, out = send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	_, n, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Equal(t, 1, n) // seul le Print-Job a créé un travail
}

func TestGetJobsAndAttributes(t *testing.T) {
	e := newEnv(t)
	uri := "ipp://h/ipp/print/bureau"
	for range 2 {
		_, out := send(t, e.printerURL("bureau"), printReq(uri), strings.NewReader(pdfBody))
		require.NotNil(t, out)
	}

	// Get-Jobs : terminés, deux groupes de travail.
	m := newReq(goipp.OpGetJobs, uri)
	m.Operation.Add(goipp.MakeAttribute("which-jobs", goipp.TagKeyword, goipp.String("completed")))
	m.Operation.Add(goipp.MakeAttribute("requested-attributes", goipp.TagKeyword, goipp.String("job-id")))
	_, out := send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	var ids []string
	for _, g := range out.Groups {
		if g.Tag == goipp.TagJobGroup {
			require.Len(t, g.Attrs, 1)
			ids = append(ids, opAttr(g.Attrs, "job-id"))
		}
	}
	assert.ElementsMatch(t, []string{"1", "2"}, ids)

	// Non terminés : aucun.
	m = newReq(goipp.OpGetJobs, uri)
	_, out = send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Empty(t, out.Job)

	// Get-Job-Attributes.
	m = newReq(goipp.OpGetJobAttributes, uri)
	m.Operation.Add(goipp.MakeAttribute("job-id", goipp.TagInteger, goipp.Integer(2)))
	_, out = send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "2", opAttr(out.Job, "job-id"))
	assert.Equal(t, "9", opAttr(out.Job, "job-state"))
	assert.Equal(t, "Rapport", opAttr(out.Job, "job-name"))
	assert.Equal(t, "alice", opAttr(out.Job, "job-originating-user-name"))
	assert.NotNil(t, find(out.Job, "time-at-creation"))
	assert.NotNil(t, find(out.Job, "time-at-processing"))
	assert.NotNil(t, find(out.Job, "time-at-completed"))
	assert.True(t, strings.HasSuffix(opAttr(out.Job, "job-printer-uri"), "/ipp/print/bureau"))

	// Par job-uri.
	m = newReq(goipp.OpGetJobAttributes, uri)
	m.Operation[2] = goipp.MakeAttribute("job-uri", goipp.TagURI, goipp.String(uri+"/1"))
	_, out = send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, "1", opAttr(out.Job, "job-id"))

	// Travail inconnu.
	m = newReq(goipp.OpGetJobAttributes, uri)
	m.Operation.Add(goipp.MakeAttribute("job-id", goipp.TagInteger, goipp.Integer(99)))
	_, out = send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotFound), out.Code)
}

func cancelReq(uri string, id int) *goipp.Message {
	m := newReq(goipp.OpCancelJob, uri)
	m.Operation.Add(goipp.MakeAttribute("job-id", goipp.TagInteger, goipp.Integer(id)))
	return m
}

func TestCancelHeldJob(t *testing.T) {
	e := newEnv(t)
	uri := "ipp://h/ipp/print/bureau"
	e.setFault(t, printer.Fault{Type: printer.FaultPaused})
	ch, cancel := e.bus.Subscribe(16)
	defer cancel()

	_, out := send(t, e.printerURL("bureau"), printReq(uri), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "4", opAttr(out.Job, "job-state"))
	assert.Equal(t, "job-hold-until-specified", opAttr(out.Job, "job-state-reasons"))

	_, out = send(t, e.printerURL("bureau"), cancelReq(uri, 1), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, job.StatusCanceled, j.Status)
	assert.NotNil(t, j.CompletedAt)
	updated := false
	for len(ch) > 0 {
		if ev := <-ch; ev.Type == events.JobUpdated {
			updated = true
		}
	}
	assert.True(t, updated, "job.updated attendu")

	m := newReq(goipp.OpGetJobAttributes, uri)
	m.Operation.Add(goipp.MakeAttribute("job-id", goipp.TagInteger, goipp.Integer(1)))
	_, out = send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, "7", opAttr(out.Job, "job-state"))
	assert.Equal(t, "job-canceled-by-user", opAttr(out.Job, "job-state-reasons"))

	// La levée de la panne ne repasse pas le travail annulé en completed.
	_, err := e.printers.ClearFault(context.Background(), "bureau")
	require.NoError(t, err)
	assert.Equal(t, job.StatusCanceled, onlyJob(t, e).Status)

	// Annuler un travail terminé : impossible.
	_, out = send(t, e.printerURL("bureau"), printReq(uri), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	_, out = send(t, e.printerURL("bureau"), cancelReq(uri, 2), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotPossible), out.Code)
}

func TestFaultOffline(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultOffline})
	hdr, err := printReq("ipp://h/ipp/print/bureau").EncodeBytes()
	require.NoError(t, err)
	resp, err := http.Post(e.printerURL("bureau"), "application/ipp", io.MultiReader(bytes.NewReader(hdr), strings.NewReader(pdfBody)))
	if err == nil {
		resp.Body.Close()
	}
	require.Error(t, err)
	_, n, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Zero(t, n)
}

func TestFaultReject(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultReject, IPPStatus: "client-error-document-format-not-supported"})
	_, out := send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(0x040A), out.Code)
	assert.Empty(t, out.Job)
	assert.Equal(t, job.StatusRejected, onlyJob(t, e).Status)

	// Sans statut ou avec un nom inconnu : server-error-busy.
	for _, name := range []string{"", "nimporte-quoi"} {
		e.setFault(t, printer.Fault{Type: printer.FaultReject, IPPStatus: name})
		_, out = send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
		require.NotNil(t, out)
		assert.Equal(t, goipp.Code(goipp.StatusErrorBusy), out.Code, name)
	}
}

func TestFaultHTTP500(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultHTTP500, Once: true})
	resp, out := send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.Nil(t, out)
	// Panne « once » consommée : le travail suivant passe.
	resp, out = send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
}

func TestFaultSlow(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultSlow, DelayMS: 300})
	start := time.Now()
	_, out := send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
}

func gpaReq(uri string, names ...string) *goipp.Message {
	m := newReq(goipp.OpGetPrinterAttributes, uri)
	if len(names) > 0 {
		a := goipp.Attribute{Name: "requested-attributes"}
		for _, n := range names {
			a.Values.Add(goipp.TagKeyword, goipp.String(n))
		}
		m.Operation.Add(a)
	}
	return m
}

func TestPrinterStateReflectsFault(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultMediaEmpty})
	_, out := send(t, e.printerURL("bureau"), gpaReq("ipp://h/ipp/print/bureau"), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "5", opAttr(out.Printer, "printer-state"))
	assert.Equal(t, "media-empty-error", opAttr(out.Printer, "printer-state-reasons"))
	// requested-attributes absent : tous les attributs.
	assert.NotNil(t, find(out.Printer, "media-col-database"))
	assert.Equal(t, "1", opAttr(out.Printer, "printer-config-change-time"))
	assert.Equal(t, "http://127.0.0.1:8631", opAttr(out.Printer, "printer-more-info"))
	uris := strs(t, out.Printer, "printer-uri-supported")
	require.Len(t, uris, 2)
	assert.True(t, strings.HasPrefix(uris[0], "ipp://127.0.0.1:"))
	assert.True(t, strings.HasPrefix(uris[1], "ipps://127.0.0.1:"))

	// Un travail est accepté et retenu, compté dans queued-job-count.
	_, out = send(t, e.printerURL("bureau"), printReq("ipp://h/ipp/print/bureau"), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.Equal(t, "4", opAttr(out.Job, "job-state"))
	_, out = send(t, e.printerURL("bureau"), gpaReq("ipp://h/ipp/print/bureau", "queued-job-count", "printer-state"), nil)
	require.NotNil(t, out)
	assert.Equal(t, "1", opAttr(out.Printer, "queued-job-count"))
	assert.Len(t, out.Printer, 2)
}

func TestUnknownPrinterNotFound(t *testing.T) {
	e := newEnv(t)
	_, out := send(t, e.printerURL("inconnue"), gpaReq("ipp://h/ipp/print/inconnue"), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(0x0406), out.Code)

	// IPP désactivé sur l'imprimante.
	p, _ := e.printers.Get("bureau")
	p.IPP.Enabled = false
	_, err := e.printers.Update(context.Background(), "bureau", p)
	require.NoError(t, err)
	_, out = send(t, e.printerURL("bureau"), gpaReq("ipp://h/ipp/print/bureau"), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(0x0406), out.Code)
}

func TestRequestVersion11(t *testing.T) {
	e := newEnv(t)
	m := gpaReq("ipp://h/ipp/print/bureau", "printer-name")
	m.Version = goipp.MakeVersion(1, 1)
	_, out := send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.MakeVersion(1, 1), out.Version)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
}

func TestHTTPMethodAndContentType(t *testing.T) {
	e := newEnv(t)
	resp, err := http.Get(e.printerURL("bureau"))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	resp, err = http.Post(e.printerURL("bureau"), "text/plain", strings.NewReader("x"))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestIdentifyAndUnsupported(t *testing.T) {
	e := newEnv(t)
	ch, cancel := e.bus.Subscribe(16)
	defer cancel()
	_, out := send(t, e.printerURL("bureau"), newReq(goipp.OpIdentifyPrinter, "ipp://h/ipp/print/bureau"), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	got := false
	for len(ch) > 0 {
		if ev := <-ch; ev.Type == events.PrinterIdentified {
			got = true
			assert.Equal(t, "bureau", ev.Data)
		}
	}
	assert.True(t, got, "printer.identified attendu")

	_, out = send(t, e.printerURL("bureau"), newReq(goipp.OpPausePrinter, "ipp://h/ipp/print/bureau"), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorOperationNotSupported), out.Code)
}

func TestFaultScopeOutsideSubmission(t *testing.T) {
	e := newEnv(t)
	// Panne « once » : les interrogations passent sans la consommer.
	e.setFault(t, printer.Fault{Type: printer.FaultHTTP500, Once: true})
	resp, out := send(t, e.printerURL("bureau"), gpaReq("ipp://h/ipp/print/bureau", "printer-name"), nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, out)
	p, _ := e.printers.Get("bureau")
	require.NotNil(t, p.Fault)

	// Panne permanente : elle s'applique aussi aux interrogations.
	e.setFault(t, printer.Fault{Type: printer.FaultOffline})
	hdr, err := gpaReq("ipp://h/ipp/print/bureau").EncodeBytes()
	require.NoError(t, err)
	r, err := http.Post(e.printerURL("bureau"), "application/ipp", bytes.NewReader(hdr))
	if err == nil {
		r.Body.Close()
	}
	require.Error(t, err)
}

func TestPrintJobCorruptGzip(t *testing.T) {
	e := newEnv(t)
	doc := make([]byte, 256<<10)
	_, err := rand.Read(doc)
	require.NoError(t, err)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write(doc)
	require.NoError(t, w.Close())
	// Flux gzip coupé au milieu : le corps HTTP est complet, la décompression échoue.
	cut := gz.Bytes()[:gz.Len()/2]
	m := printReq("ipp://h/ipp/print/bureau")
	m.Operation.Add(goipp.MakeAttribute("compression", goipp.TagKeyword, goipp.String("gzip")))
	_, out := send(t, e.printerURL("bureau"), m, bytes.NewReader(cut))
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorCompressionError), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Greater(t, j.Size, int64(0))
	assert.Contains(t, j.Reason, "Flux interrompu après")
	rc, err := e.jobs.OpenRaw(j.ID)
	require.NoError(t, err)
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, doc[:len(got)], got)
}

func TestPrintJobTruncatedBody(t *testing.T) {
	e := newEnv(t)
	hdr, err := printReq("ipp://h/ipp/print/bureau").EncodeBytes()
	require.NoError(t, err)
	sent := []byte(pdfBody)
	conn, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
	require.NoError(t, err)
	defer conn.Close()
	// Content-Length annonce 1000 octets de plus que ce qui est envoyé.
	_, err = fmt.Fprintf(conn, "POST /ipp/print/bureau HTTP/1.1\r\nHost: x\r\nContent-Type: application/ipp\r\nContent-Length: %d\r\n\r\n",
		len(hdr)+len(sent)+1000)
	require.NoError(t, err)
	_, _ = conn.Write(hdr)
	_, _ = conn.Write(sent)
	require.NoError(t, conn.(*net.TCPConn).CloseWrite())

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	var out goipp.Message
	require.NoError(t, out.DecodeBytes(data))
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)

	var j job.Job
	require.Eventually(t, func() bool {
		list, n, err := e.jobs.List(context.Background(), job.Filter{})
		if err != nil || n != 1 {
			return false
		}
		j = list[0]
		return true
	}, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Contains(t, j.Reason, fmt.Sprintf("%d octets", len(sent)))
	rc, err := e.jobs.OpenRaw(j.ID)
	require.NoError(t, err)
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, sent, got)
}

func TestRequestAttributesTooLarge(t *testing.T) {
	e := newEnv(t)
	m := printReq(bureauURI)
	// 40 valeurs de 30 Kio : plus de 1 Mio d'attributs, refusés sans tout décoder.
	big := strings.Repeat("a", 30<<10)
	for i := range 40 {
		m.Job.Add(goipp.MakeAttribute(fmt.Sprintf("x-%d", i), goipp.TagText, goipp.String(big)))
	}
	resp, out := send(t, e.printerURL("bureau"), m, strings.NewReader(pdfBody))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)
	assert.Equal(t, uint32(42), out.RequestID)
	_, n, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Equal(t, 0, n)

	// Le serveur reste utilisable.
	_, out = send(t, e.printerURL("bureau"), printReq(bureauURI), strings.NewReader(pdfBody))
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
}

func TestPrintJobLargeDocumentAccepted(t *testing.T) {
	e := newEnv(t)
	doc := "%PDF-1.7\n" + strings.Repeat("x", 5<<20)
	_, out := send(t, e.printerURL("bureau"), printReq(bureauURI), strings.NewReader(doc))
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, int64(len(doc)), j.Size)
	assert.Equal(t, job.StatusCompleted, j.Status)
}
