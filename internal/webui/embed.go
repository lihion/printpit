// Package webui embarque l'IHM web (build Vite copié dans dist/).
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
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
		if name != "" && name != builtPage && name != fallbackPage {
			if info, err := fs.Stat(sub, name); err == nil && !info.IsDir() {
				http.ServeFileFS(w, r, sub, name)
				return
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
