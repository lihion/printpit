package webui

import (
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandlerServesIndexAndFallback(t *testing.T) {
	h := Handler()
	for _, p := range []string{"/", "/printers/x", "/index.html"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		require.Equal(t, http.StatusOK, rec.Code, p)
		assert.Contains(t, rec.Body.String(), `<div id="app">`, p)
		assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"), p)
	}
}

func TestHandlerServesPrinterIcon(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, IconPath, nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
	img, err := png.Decode(rec.Body)
	require.NoError(t, err)
	assert.Equal(t, 128, img.Bounds().Dx())
	assert.Equal(t, 128, img.Bounds().Dy())
}

func TestHandlerPrefersBuiltApp(t *testing.T) {
	built := fstest.MapFS{
		"index.html": {Data: []byte("secours")},
		"app.html":   {Data: []byte("ihm construite")},
	}
	for _, p := range []string{"/", "/jobs", "/index.html", "/app.html"} {
		rec := httptest.NewRecorder()
		handler(built).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		require.Equal(t, http.StatusOK, rec.Code, p)
		assert.Equal(t, "ihm construite", rec.Body.String(), p)
	}

	// Sans app.html (image Docker : index.html construit), index.html est servi.
	rec := httptest.NewRecorder()
	handler(fstest.MapFS{"index.html": {Data: []byte("docker")}}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Equal(t, "docker", rec.Body.String())
}
