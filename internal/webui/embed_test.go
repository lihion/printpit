package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
