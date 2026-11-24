package api

import (
	"crypto/subtle"
	"net/http"

	"github.com/printpit/printpit/internal/webui"
)

// basicAuth protège tout sauf /api/v1/health et l'icône d'imprimante (lue sans
// identifiants par les clients IPP, printer-icons) quand user est non vide.
func basicAuth(user, pass string, next http.Handler) http.Handler {
	if user == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" || r.URL.Path == webui.IconPath {
			next.ServeHTTP(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		// Les deux comparaisons sont toujours évaluées (temps constant).
		userOK := subtle.ConstantTimeCompare([]byte(u), []byte(user)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(p), []byte(pass)) == 1
		if !ok || !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="printpit"`)
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentification requise")
			return
		}
		next.ServeHTTP(w, r)
	})
}
