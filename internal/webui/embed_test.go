package webui

import (
	"bytes"
	"compress/gzip"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// gzipped compresse data comme le script de construction (gzip -9).
func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	require.NoError(t, err)
	_, err = zw.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func precompressedFS(t *testing.T) fstest.MapFS {
	return fstest.MapFS{
		"index.html":                   {Data: []byte("secours")},
		"app.html":                     {Data: []byte("ihm construite")},
		"assets/index-abc.js":          {Data: []byte("console.log(1)")},
		"assets/pdf.worker-xyz.mjs.gz": {Data: gzipped(t, []byte("export const worker = 1;"))},
		"assets/index-abc.css.gz":      {Data: gzipped(t, []byte("body{margin:0}"))},
	}
}

func TestHandlerServesPrecompressedAsset(t *testing.T) {
	h := handler(precompressedFS(t))
	cases := []struct {
		path, ctype, plain string
	}{
		{"/assets/pdf.worker-xyz.mjs", "text/javascript; charset=utf-8", "export const worker = 1;"},
		{"/assets/index-abc.css", "text/css; charset=utf-8", "body{margin:0}"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.Header.Set("Accept-Encoding", "br, GZIP;q=0.8")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, c.path)
		assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"), c.path)
		assert.Equal(t, "Accept-Encoding", rec.Header().Get("Vary"), c.path)
		assert.Equal(t, c.ctype, rec.Header().Get("Content-Type"), c.path)
		zr, err := gzip.NewReader(rec.Body)
		require.NoError(t, err, c.path)
		got, err := io.ReadAll(zr)
		require.NoError(t, err, c.path)
		assert.Equal(t, c.plain, string(got), c.path)
	}
}

func TestHandlerDecompressesWithoutAcceptEncoding(t *testing.T) {
	h := handler(precompressedFS(t))
	for _, ae := range []string{"", "br", "gzip;q=0", "identity", "*;q=1, gzip;q=0"} {
		req := httptest.NewRequest(http.MethodGet, "/assets/pdf.worker-xyz.mjs", nil)
		if ae != "" {
			req.Header.Set("Accept-Encoding", ae)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, ae)
		assert.Empty(t, rec.Header().Get("Content-Encoding"), ae)
		assert.Equal(t, "Accept-Encoding", rec.Header().Get("Vary"), ae)
		assert.Equal(t, "text/javascript; charset=utf-8", rec.Header().Get("Content-Type"), ae)
		assert.Equal(t, "export const worker = 1;", rec.Body.String(), ae)
	}
}

func TestHandlerPlainAssetAndFallbackUnchanged(t *testing.T) {
	h := handler(precompressedFS(t))

	// Petit fichier non compressé : servi tel quel, sans Content-Encoding.
	req := httptest.NewRequest(http.MethodGet, "/assets/index-abc.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get("Content-Encoding"))
	assert.Equal(t, "console.log(1)", rec.Body.String())

	// Le .gz n'est jamais servi sous son propre nom, et un asset absent ou un
	// chemin client retombent sur la page d'entrée.
	for _, p := range []string{"/assets/index-abc.css.gz", "/assets/absent.js", "/jobs/42", "/"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, p)
		assert.Equal(t, "ihm construite", rec.Body.String(), p)
		assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"), p)
		assert.Empty(t, rec.Header().Get("Content-Encoding"), p)
	}
}

func TestHandlerAssetCacheHeaders(t *testing.T) {
	h := handler(precompressedFS(t))
	for _, c := range []struct{ path, ae string }{
		{"/assets/index-abc.js", "gzip"},
		{"/assets/index-abc.css", "gzip"},
		{"/assets/index-abc.css", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		if c.ae != "" {
			req.Header.Set("Accept-Encoding", c.ae)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, c.path)
		assert.Equal(t, "public, max-age=31536000, immutable", rec.Header().Get("Cache-Control"), c.path)
	}
	// La page d'entrée reste en no-cache.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/absent.js", nil))
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
}

func TestHandlerCompressedIgnoresRange(t *testing.T) {
	fsys := precompressedFS(t)
	req := httptest.NewRequest(http.MethodGet, "/assets/index-abc.css", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Range", "bytes=0-3")
	req.Header.Set("If-Range", "x")
	rec := httptest.NewRecorder()
	handler(fsys).ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get("Accept-Ranges"))
	assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
	assert.Equal(t, strconv.Itoa(len(fsys["assets/index-abc.css.gz"].Data)), rec.Header().Get("Content-Length"))
	assert.Equal(t, fsys["assets/index-abc.css.gz"].Data, rec.Body.Bytes())

	// HEAD : en-têtes sans corps.
	req = httptest.NewRequest(http.MethodHead, "/assets/index-abc.css", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	handler(fsys).ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Body.Bytes())
}
