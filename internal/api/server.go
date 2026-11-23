// Package api expose l'API REST, le flux SSE et l'authentification basique.
package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"

	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/raw"
	"github.com/printpit/printpit/internal/services"
)

// Deps regroupe les services dont l'API dépend. Raw peut être nil (listener absent).
type Deps struct {
	Printers *printer.Service
	Jobs     *job.Service
	Raw      *raw.Manager
	Bus      *events.Bus
	Services *services.Registry // état des services réseau (nil : tous désactivés)
	AuthUser string
	AuthPass string
	Variant  string // "latest"
}

type server struct {
	Deps
}

// NewServer construit le routeur. ui sert les routes hors API (nil : 404).
func NewServer(deps Deps, ui http.Handler) http.Handler {
	if deps.Variant == "" {
		deps.Variant = "latest"
	}
	s := &server{Deps: deps}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/presets", s.presets)
	mux.HandleFunc("GET /api/v1/services", s.listServices)

	mux.HandleFunc("GET /api/v1/printers", s.listPrinters)
	mux.HandleFunc("POST /api/v1/printers", s.createPrinter)
	mux.HandleFunc("GET /api/v1/printers/{slug}", s.getPrinter)
	mux.HandleFunc("PUT /api/v1/printers/{slug}", s.updatePrinter)
	mux.HandleFunc("DELETE /api/v1/printers/{slug}", s.deletePrinter)
	mux.HandleFunc("PUT /api/v1/printers/{slug}/fault", s.setFault)
	mux.HandleFunc("DELETE /api/v1/printers/{slug}/fault", s.clearFault)

	mux.HandleFunc("GET /api/v1/jobs", s.listJobs)
	mux.HandleFunc("DELETE /api/v1/jobs", s.deleteAllJobs)
	mux.HandleFunc("GET /api/v1/jobs/wait", s.waitJob)
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.getJob)
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", s.deleteJob)
	mux.HandleFunc("GET /api/v1/jobs/{id}/raw", s.jobRaw)
	mux.HandleFunc("GET /api/v1/jobs/{id}/render/{page}", s.render)

	mux.HandleFunc("GET /api/v1/events", s.events)

	// Une route /api/ inconnue ne doit jamais tomber sur l'IHM.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "route inconnue")
	})
	if ui != nil {
		mux.Handle("/", ui)
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "not_found", "route inconnue")
		})
	}
	return basicAuth(deps.AuthUser, deps.AuthPass, requireJSON(mux))
}

// requireJSON protège contre le CSRF : un formulaire HTML ne peut pas émettre
// application/json sans prévol CORS, donc POST et PUT l'exigent (415 sinon).
func requireJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type application/json requis")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "variant": s.Variant})
}

func (s *server) presets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, printer.Presets())
}

func (s *server) render(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": "render_unavailable", "variant": s.Variant})
}

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Default().Error("écriture de la réponse JSON", "err", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorBody{Error: code, Message: msg})
}

// writeErr traduit une erreur de service en réponse HTTP.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, printer.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, printer.ErrInvalid):
		writeError(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, printer.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, printer.ErrReadOnly):
		writeError(w, http.StatusConflict, "read_only", err.Error())
	default:
		slog.Default().Error("erreur interne de l'API", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// decodeBody lit un corps JSON en refusant les champs inconnus.
func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
