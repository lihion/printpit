package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/services"
	"github.com/printpit/printpit/internal/store"
	"github.com/printpit/printpit/internal/webui"
)

type env struct {
	srv  *httptest.Server
	deps Deps
	st   *store.Store
}

func newEnv(t *testing.T, user, pass string, ui http.Handler) *env {
	t.Helper()
	st, err := store.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	ps := printer.NewService(st, bus)
	require.NoError(t, ps.Load(context.Background()))
	js := job.NewService(st, ps, bus, 1<<20, time.Now)
	deps := Deps{Printers: ps, Jobs: js, Bus: bus, AuthUser: user, AuthPass: pass, Variant: "latest"}
	srv := httptest.NewServer(NewServer(deps, ui))
	t.Cleanup(srv.Close)
	return &env{srv: srv, deps: deps, st: st}
}

func (e *env) do(t *testing.T, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, b
}

func (e *env) createZebra(t *testing.T, slug string, port int) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"preset": "zebra-zd421-203",
		"slug":   slug,
		"raw":    map[string]any{"enabled": true, "port": port},
	})
	resp, b := e.do(t, "POST", "/api/v1/printers", string(body))
	require.Equal(t, http.StatusCreated, resp.StatusCode, string(b))
}

func (e *env) ingest(t *testing.T, slug, body string) job.Job {
	t.Helper()
	j, err := e.deps.Jobs.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: slug, Protocol: "raw", ClientAddr: "127.0.0.1:1", Body: strings.NewReader(body),
	})
	require.NoError(t, err)
	return j
}

func TestHealthNoAuth(t *testing.T) {
	e := newEnv(t, "u", "p", nil)
	resp, b := e.do(t, "GET", "/api/v1/health", "")
	assert.Equal(t, 200, resp.StatusCode)
	assert.JSONEq(t, `{"status":"ok","variant":"latest"}`, string(b))
}

func TestAuthRequired(t *testing.T) {
	e := newEnv(t, "u", "p", nil)
	resp, _ := e.do(t, "GET", "/api/v1/printers", "")
	assert.Equal(t, 401, resp.StatusCode)
	assert.Equal(t, `Basic realm="printpit"`, resp.Header.Get("WWW-Authenticate"))

	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/printers", nil)
	req.SetBasicAuth("u", "p")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, 200, resp.StatusCode)

	req.SetBasicAuth("u", "bad")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, 401, resp.StatusCode)
}

func TestCreateFromPreset(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, b := e.do(t, "POST", "/api/v1/printers", `{"preset":"zebra-zd421-203","slug":"z1","raw":{"enabled":true,"port":9150}}`)
	require.Equal(t, 201, resp.StatusCode, string(b))
	var got map[string]any
	require.NoError(t, json.Unmarshal(b, &got))
	assert.Equal(t, "Zebra", got["make"])
	assert.Equal(t, "z1", got["slug"])
	assert.Contains(t, got, "listener")

	resp, b = e.do(t, "GET", "/api/v1/printers", "")
	require.Equal(t, 200, resp.StatusCode)
	var list []map[string]any
	require.NoError(t, json.Unmarshal(b, &list))
	require.Len(t, list, 1)
	assert.Equal(t, "Zebra", list[0]["make"])
	assert.Contains(t, list[0], "listener")

	resp, _ = e.do(t, "POST", "/api/v1/printers", `{"preset":"zebra-zd421-203","slug":"z1","raw":{"enabled":true,"port":9151}}`)
	assert.Equal(t, 409, resp.StatusCode)
}

func TestCreateValidationError(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, b := e.do(t, "POST", "/api/v1/printers", `{"slug":"BAD SLUG","name":"x"}`)
	assert.Equal(t, 400, resp.StatusCode)
	var eb errorBody
	require.NoError(t, json.Unmarshal(b, &eb))
	assert.Equal(t, "validation", eb.Error)
	assert.Contains(t, eb.Message, "slug invalide")

	resp, b = e.do(t, "POST", "/api/v1/printers", `{"preset":"nope","slug":"a"}`)
	assert.Equal(t, 400, resp.StatusCode, string(b))
	resp, b = e.do(t, "POST", "/api/v1/printers", `{"slug":"a","inconnu":1}`)
	assert.Equal(t, 400, resp.StatusCode, string(b))
}

func TestPrinterNotFound(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, b := e.do(t, "GET", "/api/v1/printers/nope", "")
	assert.Equal(t, 404, resp.StatusCode)
	assert.Contains(t, string(b), `"not_found"`)
}

func TestFaultEndpoints(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z1", 9150)
	resp, b := e.do(t, "PUT", "/api/v1/printers/z1/fault", `{"type":"offline","once":false}`)
	require.Equal(t, 200, resp.StatusCode, string(b))
	var p map[string]any
	require.NoError(t, json.Unmarshal(b, &p))
	assert.Equal(t, "offline", p["fault"].(map[string]any)["type"])

	resp, b = e.do(t, "PUT", "/api/v1/printers/z1/fault", `{"type":"bogus"}`)
	assert.Equal(t, 400, resp.StatusCode, string(b))

	resp, b = e.do(t, "DELETE", "/api/v1/printers/z1/fault", "")
	require.Equal(t, 200, resp.StatusCode)
	require.NoError(t, json.Unmarshal(b, &p))
	assert.Nil(t, p["fault"])

	resp, _ = e.do(t, "DELETE", "/api/v1/printers/z1", "")
	assert.Equal(t, 204, resp.StatusCode)
}

func TestJobsListAndRaw(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z1", 9150)
	payload := "^XA^FDhello^FS^XZ"
	j := e.ingest(t, "z1", payload)

	resp, b := e.do(t, "GET", "/api/v1/jobs?printer=z1", "")
	require.Equal(t, 200, resp.StatusCode)
	var list struct {
		Total int       `json:"total"`
		Jobs  []job.Job `json:"jobs"`
	}
	require.NoError(t, json.Unmarshal(b, &list))
	assert.Equal(t, 1, list.Total)
	require.Len(t, list.Jobs, 1)
	assert.Equal(t, j.ID, list.Jobs[0].ID)

	resp, b = e.do(t, "GET", "/api/v1/jobs?since=hier", "")
	assert.Equal(t, 400, resp.StatusCode, string(b))

	resp, b = e.do(t, "GET", "/api/v1/jobs/"+j.ID+"/raw", "")
	require.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, payload, string(b))
	assert.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"))
	assert.Empty(t, resp.Header.Get("Content-Disposition"))

	resp, _ = e.do(t, "GET", "/api/v1/jobs/"+j.ID+"/raw?download=1", "")
	require.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, fmt.Sprintf(`attachment; filename="%d.zpl"`, j.Number), resp.Header.Get("Content-Disposition"))

	resp, _ = e.do(t, "GET", "/api/v1/jobs/"+j.ID, "")
	assert.Equal(t, 200, resp.StatusCode)
	resp, _ = e.do(t, "GET", "/api/v1/jobs/inconnu", "")
	assert.Equal(t, 404, resp.StatusCode)

	resp, _ = e.do(t, "DELETE", "/api/v1/jobs/"+j.ID, "")
	assert.Equal(t, 204, resp.StatusCode)
	e.ingest(t, "z1", payload)
	resp, _ = e.do(t, "DELETE", "/api/v1/jobs", "")
	assert.Equal(t, 204, resp.StatusCode)
	_, b = e.do(t, "GET", "/api/v1/jobs", "")
	assert.JSONEq(t, `{"total":0,"jobs":[]}`, string(b))
}

func TestPrinterProtocolTogglesRoundTrip(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z1", 9150)
	_, b := e.do(t, "GET", "/api/v1/printers/z1", "")
	var p map[string]any
	require.NoError(t, json.Unmarshal(b, &p))
	p["ipp"] = map[string]any{"enabled": true}
	p["lpd"] = map[string]any{"enabled": true}
	p["mdns"] = false
	body, _ := json.Marshal(p)
	resp, b := e.do(t, "PUT", "/api/v1/printers/z1", string(body))
	require.Equal(t, 200, resp.StatusCode, string(b))

	_, b = e.do(t, "GET", "/api/v1/printers/z1", "")
	var got struct {
		IPP  struct{ Enabled bool } `json:"ipp"`
		LPD  struct{ Enabled bool } `json:"lpd"`
		MDNS bool                   `json:"mdns"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	assert.True(t, got.IPP.Enabled)
	assert.True(t, got.LPD.Enabled)
	assert.False(t, got.MDNS)
}

func TestJobsFilterProtocol(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z1", 9150)
	e.ingest(t, "z1", "^XA^XZ")
	j, err := e.deps.Jobs.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug: "z1", Protocol: "lpd", ClientAddr: "127.0.0.1:2", Body: strings.NewReader("^XA^XZ"),
	})
	require.NoError(t, err)

	list := func(query string) (int, []job.Job) {
		resp, b := e.do(t, "GET", "/api/v1/jobs"+query, "")
		require.Equal(t, 200, resp.StatusCode, string(b))
		var out struct {
			Total int       `json:"total"`
			Jobs  []job.Job `json:"jobs"`
		}
		require.NoError(t, json.Unmarshal(b, &out))
		return out.Total, out.Jobs
	}
	total, jobs := list("?protocol=lpd")
	assert.Equal(t, 1, total)
	require.Len(t, jobs, 1)
	assert.Equal(t, j.ID, jobs[0].ID)
	total, _ = list("?protocol=raw")
	assert.Equal(t, 1, total)
	total, _ = list("?protocol=ipp")
	assert.Equal(t, 0, total)
	total, _ = list("?protocol=ipps")
	assert.Equal(t, 0, total)
	total, _ = list("?protocol=")
	assert.Equal(t, 2, total)
	total, _ = list("")
	assert.Equal(t, 2, total)
}

func TestJobsFilterProtocolInvalid(t *testing.T) {
	e := newEnv(t, "", "", nil)
	for _, v := range []string{"IPP", "Raw", "http", "ipp%20", "lpr"} {
		resp, b := e.do(t, "GET", "/api/v1/jobs?protocol="+v, "")
		assert.Equal(t, 400, resp.StatusCode, v)
		var body map[string]string
		require.NoError(t, json.Unmarshal(b, &body), v)
		assert.Equal(t, "bad_request", body["error"])
		assert.Contains(t, body["message"], "protocol")
	}
}

func TestWaitTimeout(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, b := e.do(t, "GET", "/api/v1/jobs/wait?timeout=100ms", "")
	assert.Equal(t, 408, resp.StatusCode)
	assert.JSONEq(t, `{"error":"timeout"}`, string(b))
}

func TestWaitReturnsJob(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z1", 9150)
	go func() {
		time.Sleep(150 * time.Millisecond)
		e.ingest(t, "z1", "^XA^XZ")
	}()
	resp, b := e.do(t, "GET", "/api/v1/jobs/wait?printer=z1&timeout=5s", "")
	require.Equal(t, 200, resp.StatusCode, string(b))
	var j job.Job
	require.NoError(t, json.Unmarshal(b, &j))
	assert.Equal(t, "z1", j.PrinterSlug)
}

func TestSSEReceivesJobCreated(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z1", 9150)

	resp, err := http.Get(e.srv.URL + "/api/v1/events")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))

	j := e.ingest(t, "z1", "^XA^XZ")

	sc := bufio.NewScanner(resp.Body)
	var evt, data string
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			evt = v
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			data = v
			break
		}
	}
	assert.Equal(t, events.JobCreated, evt)
	assert.Contains(t, data, j.ID)
}

func TestSSEPing(t *testing.T) {
	old := pingInterval
	pingInterval = 20 * time.Millisecond
	t.Cleanup(func() { pingInterval = old })
	e := newEnv(t, "", "", nil)
	resp, err := http.Get(e.srv.URL + "/api/v1/events")
	require.NoError(t, err)
	defer resp.Body.Close()
	buf := make([]byte, 7)
	_, err = io.ReadFull(resp.Body, buf)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(buf, []byte(": ping")))
}

func TestUIFallbackAndUnknownAPI(t *testing.T) {
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("UI")) })
	e := newEnv(t, "", "", ui)
	_, b := e.do(t, "GET", "/une/route", "")
	assert.Equal(t, "UI", string(b))
	resp, b := e.do(t, "GET", "/api/v1/inconnu", "")
	assert.Equal(t, 404, resp.StatusCode)
	assert.Contains(t, string(b), "not_found")

	e2 := newEnv(t, "", "", nil)
	resp, _ = e2.do(t, "GET", "/", "")
	assert.Equal(t, 404, resp.StatusCode)
}

func TestPresetsLowerCamelKeys(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, b := e.do(t, "GET", "/api/v1/presets", "")
	require.Equal(t, 200, resp.StatusCode)
	var list []map[string]any
	require.NoError(t, json.Unmarshal(b, &list))
	require.NotEmpty(t, list)
	for _, p := range list {
		assert.Contains(t, p, "id")
		assert.Contains(t, p, "label")
		assert.Contains(t, p, "printer")
		assert.NotContains(t, p, "ID")
	}
}

func TestMutationsRequireJSONContentType(t *testing.T) {
	e := newEnv(t, "", "", nil)
	for _, tc := range []struct{ method, path, ctype string }{
		{"POST", "/api/v1/printers", "text/plain"},
		{"POST", "/api/v1/printers", "application/x-www-form-urlencoded"},
		{"POST", "/api/v1/printers", ""},
		{"PUT", "/api/v1/printers/z1/fault", "text/plain"},
	} {
		req, err := http.NewRequest(tc.method, e.srv.URL+tc.path, strings.NewReader(`{"type":"offline"}`))
		require.NoError(t, err)
		if tc.ctype != "" {
			req.Header.Set("Content-Type", tc.ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode, tc.ctype)
		require.JSONEq(t, `{"error":"unsupported_media_type","message":"Content-Type application/json requis"}`, string(b))
	}
	// Les paramètres de type média sont acceptés.
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/printers", strings.NewReader(`{"slug":"a","inconnu":1}`))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestPutPrinterIgnoresListenerField(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, _ := e.do(t, "POST", "/api/v1/printers", `{"preset":"zebra-zd421-203","slug":"z1","raw":{"enabled":true,"port":9160}}`)
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	resp, b := e.do(t, "GET", "/api/v1/printers/z1", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	resp, b = e.do(t, "PUT", "/api/v1/printers/z1", string(b))
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
}

func TestServicesEndpoint(t *testing.T) {
	e := newEnv(t, "", "", nil)
	resp, body := e.do(t, http.MethodGet, "/api/v1/services", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var got map[string]map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	for _, n := range []string{"ipp", "lpd", "snmp", "mdns"} {
		require.Contains(t, got, n)
		assert.Equal(t, false, got[n]["enabled"])
	}

	reg := services.NewRegistry()
	reg.Set("ipp", services.Status{Enabled: true, Error: "port pris"})
	e.deps.Services = reg
	srv := httptest.NewServer(NewServer(e.deps, nil))
	defer srv.Close()
	r, err := http.Get(srv.URL + "/api/v1/services")
	require.NoError(t, err)
	defer r.Body.Close()
	require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
	assert.Equal(t, "port pris", got["ipp"]["error"])
	assert.Equal(t, true, got["ipp"]["enabled"])
}

// L'icône d'imprimante (printer-icons) est lue par les clients IPP sans identifiants.
func TestPrinterIconNoAuth(t *testing.T) {
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	e := newEnv(t, "u", "p", ui)
	resp, _ := e.do(t, "GET", webui.IconPath, "")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	resp, _ = e.do(t, "GET", "/", "")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestRawContentTypePDF(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.createZebra(t, "z2", 19101)
	j := e.ingest(t, "z2", "%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n")
	require.Equal(t, "pdf", string(j.Language))

	resp, b := e.do(t, "GET", "/api/v1/jobs/"+j.ID+"/raw", "")
	require.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, "application/pdf", resp.Header.Get("Content-Type"))
	assert.Empty(t, resp.Header.Get("Content-Disposition"))
	assert.Contains(t, string(b), "%PDF-1.4")

	resp, _ = e.do(t, "GET", "/api/v1/jobs/"+j.ID+"/raw?download=1", "")
	assert.Equal(t, "application/pdf", resp.Header.Get("Content-Type"))
	assert.Equal(t, fmt.Sprintf(`attachment; filename="%d.pdf"`, j.Number), resp.Header.Get("Content-Disposition"))
}
