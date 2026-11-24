package api

import (
	"io"
	"net/http"
	"strconv"

	"github.com/printpit/printpit/internal/job"
)

// render sert l'aperçu PNG d'une page (à partir de 1) selon l'état du rendu.
func (s *server) render(w http.ResponseWriter, r *http.Request) {
	page, err := strconv.Atoi(r.PathValue("page"))
	if err != nil || page < 1 {
		writeError(w, http.StatusNotFound, "not_found", "page inexistante")
		return
	}
	j, err := s.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	switch j.RenderStatus {
	case job.RenderPending:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "render_pending"})
		return
	case job.RenderFailed:
		msg := j.RenderError
		if msg == "" {
			msg = "erreur de rendu"
		}
		writeError(w, http.StatusUnprocessableEntity, "render_failed", msg)
		return
	case job.RenderDone:
	default:
		writeJSON(w, http.StatusConflict, map[string]string{
			"error":   "render_unavailable",
			"variant": s.Variant,
		})
		return
	}
	rc, err := s.Jobs.OpenPage(j.ID, page)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	untrustedHeaders(w)
	w.Header().Set("Content-Type", "image/png")
	_, _ = io.Copy(w, rc)
}

// untrustedHeaders protège une réponse au contenu fourni par un client (brut
// capturé, page rendue depuis ce brut) : le navigateur ne renifle pas son type
// (nosniff) et, ouverte comme document, elle est isolée de l'origine du site
// (CSP sandbox : ni script ni accès aux cookies). Sans effet sur un <img>
// ni sur une lecture par fetch (pdf.js), la CSP d'une réponse ne
// s'appliquant qu'aux documents et workers créés à partir d'elle.
func untrustedHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
}
