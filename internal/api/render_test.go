package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

// textRenderer déclare le texte rendable et ignore les mises en file.
type textRenderer struct{}

func (*textRenderer) Renderable(l printer.Language) bool { return l == printer.LangText }
func (*textRenderer) Enqueue(string)                     {}

func TestRenderAPI(t *testing.T) {
	e := newEnv(t, "", "", nil)
	ctx := context.Background()
	e.deps.Jobs.SetRenderer(&textRenderer{})

	unavailable := e.ingest(t, "p", "^XA^XZ") // ZPL : aucun moteur ici
	pending := e.ingest(t, "p", "en attente")
	done := e.ingest(t, "p", "rendu")
	failed := e.ingest(t, "p", "échec")
	silent := e.ingest(t, "p", "échec muet")
	require.Equal(t, job.RenderNone, unavailable.RenderStatus)
	require.Equal(t, job.RenderPending, pending.RenderStatus)

	require.NoError(t, e.st.WritePage(done.ID, 1, strings.NewReader("\x89PNG-page-1")))
	require.NoError(t, e.st.WritePage(done.ID, 2, strings.NewReader("\x89PNG-page-2")))
	require.NoError(t, e.deps.Jobs.FinishRender(ctx, done.ID, 2, "", false))
	require.NoError(t, e.deps.Jobs.FinishRender(ctx, failed.ID, 0, "en-tête raster invalide", true))
	require.NoError(t, e.deps.Jobs.FinishRender(ctx, silent.ID, 0, "", true))

	path := func(id, page string) string { return "/api/v1/jobs/" + id + "/render/" + page }

	resp, b := e.do(t, "GET", path(done.ID, "2"), "")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	assert.Equal(t, "\x89PNG-page-2", string(b))

	for _, page := range []string{"0", "3", "-1", "abc"} {
		resp, _ = e.do(t, "GET", path(done.ID, page), "")
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "page %s", page)
	}
	resp, _ = e.do(t, "GET", path("INCONNU", "1"), "")
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	resp, b = e.do(t, "GET", path(pending.ID, "1"), "")
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
	assert.JSONEq(t, `{"error":"render_pending"}`, string(b))

	resp, b = e.do(t, "GET", path(unavailable.ID, "1"), "")
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
	assert.JSONEq(t, `{"error":"render_unavailable","variant":"latest"}`, string(b))

	resp, b = e.do(t, "GET", path(failed.ID, "1"), "")
	assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
	assert.JSONEq(t, `{"error":"render_failed","message":"en-tête raster invalide"}`, string(b))

	resp, b = e.do(t, "GET", path(silent.ID, "1"), "")
	assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
	assert.JSONEq(t, `{"error":"render_failed","message":"erreur de rendu"}`, string(b))

	// GET /jobs/{id} expose l'état du rendu.
	resp, b = e.do(t, "GET", "/api/v1/jobs/"+failed.ID, "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body map[string]any
	require.NoError(t, json.Unmarshal(b, &body))
	assert.Equal(t, true, body["renderable"])
	assert.Equal(t, "failed", body["renderStatus"])
	assert.Equal(t, "en-tête raster invalide", body["renderError"])
}

// Le brut et les pages rendues sont des contenus non fiables : jamais
// interprétés comme une page du site (pas de reniflage, document isolé).
func TestUntrustedContentHeaders(t *testing.T) {
	e := newEnv(t, "", "", nil)
	e.deps.Jobs.SetRenderer(&textRenderer{})
	j := e.ingest(t, "p", "<html><script>alert(1)</script></html>")
	require.NoError(t, e.st.WritePage(j.ID, 1, strings.NewReader("\x89PNG-page-1")))
	require.NoError(t, e.deps.Jobs.FinishRender(context.Background(), j.ID, 1, "", false))

	for _, p := range []string{
		"/api/v1/jobs/" + j.ID + "/raw",
		"/api/v1/jobs/" + j.ID + "/raw?download=1",
		"/api/v1/jobs/" + j.ID + "/render/1",
	} {
		resp, _ := e.do(t, "GET", p, "")
		require.Equal(t, http.StatusOK, resp.StatusCode, p)
		assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"), p)
		assert.Equal(t, "sandbox", resp.Header.Get("Content-Security-Policy"), p)
	}
}
