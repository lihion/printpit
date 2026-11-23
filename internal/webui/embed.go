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
// index.html (routage côté client). Les répertoires ne sont jamais listés.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err) // dist est garanti par go:embed
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Icône générée annoncée en IPP (printer-icons).
		if r.URL.Path == IconPath {
			serveIcon(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "" {
			if info, err := fs.Stat(sub, name); err == nil && !info.IsDir() {
				if name != "index.html" {
					http.ServeFileFS(w, r, sub, name)
					return
				}
			}
		}
		// index.html est servi directement (ServeFile redirigerait /index.html vers ./).
		data, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "index.html absent", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	})
}
