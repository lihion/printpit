// Package webui embarque l'IHM web (build Vite copié dans dist/).
package webui

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

//go:embed all:dist
var distFS embed.FS

// Handler sert l'IHM embarquée : tout chemin qui n'est pas un fichier retombe sur
// la page d'entrée (routage côté client). Les répertoires ne sont jamais listés.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err) // dist est garanti par go:embed
	}
	return handler(sub)
}

// Pages d'entrée : app.html est l'IHM copiée par scripts/build-web (non
// versionnée) ; index.html est la page de secours versionnée, ou l'IHM
// construite dans l'image Docker.
const (
	builtPage    = "app.html"
	fallbackPage = "index.html"
)

func handler(sub fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Icône générée annoncée en IPP (printer-icons).
		if r.URL.Path == IconPath {
			serveIcon(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		// Les .gz ne sont jamais servis sous leur propre nom : ils ne sont
		// qu'une représentation de l'asset d'origine.
		if name != "" && name != builtPage && name != fallbackPage && !strings.HasSuffix(name, gzSuffix) {
			if info, err := fs.Stat(sub, name); err == nil && !info.IsDir() {
				setAssetCache(w, name)
				http.ServeFileFS(w, r, sub, name)
				return
			}
			if info, err := fs.Stat(sub, name+gzSuffix); err == nil && !info.IsDir() {
				if serveGzip(w, r, sub, name) {
					return
				}
			}
		}
		// La page d'entrée est servie directement (ServeFile redirigerait /index.html vers ./).
		data, err := fs.ReadFile(sub, builtPage)
		if err != nil {
			data, err = fs.ReadFile(sub, fallbackPage)
		}
		if err != nil {
			http.Error(w, "index.html absent", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	})
}

// gzSuffix marque un asset précompressé par la construction de l'IHM
// (web/scripts/compress.mjs) : seul nom.gz est embarqué pour les gros fichiers.
const gzSuffix = ".gz"

// serveGzip sert l'asset name depuis name.gz : tel quel avec Content-Encoding
// gzip si le client l'accepte, décompressé à la volée sinon. Le Content-Type
// suit l'extension d'origine. Retourne false si le .gz est illisible (la
// requête retombe alors sur la page d'entrée).
func serveGzip(w http.ResponseWriter, r *http.Request, sub fs.FS, name string) bool {
	data, err := fs.ReadFile(sub, name+gzSuffix)
	if err != nil {
		return false
	}
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		setGzipHeaders(w, name)
		h := w.Header()
		h.Set("Content-Encoding", "gzip")
		// Range et If-Range ignorés : des plages sur le flux compressé seraient
		// ambiguës pour les clients (et sans intérêt pour des assets de cette
		// taille) ; la réponse est toujours complète.
		h.Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return true
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return false
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		return false
	}
	setGzipHeaders(w, name)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(plain))
	return true
}

// setGzipHeaders pose les en-têtes communs aux deux représentations d'un
// asset précompressé : Vary, Content-Type d'après l'extension d'origine, cache.
func setGzipHeaders(w http.ResponseWriter, name string) {
	h := w.Header()
	h.Set("Vary", "Accept-Encoding")
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h.Set("Content-Type", ctype)
	setAssetCache(w, name)
}

// setAssetCache met en cache longue durée les fichiers de assets/ : Vite y
// place des noms hachés par contenu, une nouvelle version change donc d'URL.
// La page d'entrée, elle, reste en no-cache.
func setAssetCache(w http.ResponseWriter, name string) {
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
}

// acceptsGzip dit si l'en-tête Accept-Encoding autorise gzip avec une qualité
// non nulle ; « * » ne vaut que si gzip n'est pas cité explicitement.
func acceptsGzip(header string) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, part := range strings.Split(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		switch strings.ToLower(strings.TrimSpace(coding)) {
		case "gzip", "x-gzip":
			gzipQ = q
		case "*":
			starQ = q
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}
