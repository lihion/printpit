package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

const (
	defaultLimit = 50
	maxLimit     = 500

	defaultWait = 30 * time.Second
	maxWait     = 120 * time.Second
)

// rawTypes associe un langage à son extension et son type MIME de téléchargement.
var rawTypes = map[printer.Language]struct{ ext, mime string }{
	printer.LangPDF:        {"pdf", "application/pdf"},
	printer.LangPostScript: {"ps", "application/postscript"},
	printer.LangPCL:        {"pcl", "application/octet-stream"},
	printer.LangZPL:        {"zpl", "application/vnd.zebra-zpl"},
	printer.LangEPL:        {"epl", "application/octet-stream"},
	printer.LangESCPOS:     {"bin", "application/octet-stream"},
	printer.LangText:       {"txt", "application/octet-stream"},
	printer.LangPWGRaster:  {"pwg", "application/octet-stream"},
	printer.LangURF:        {"urf", "application/octet-stream"},
	printer.LangBinary:     {"bin", "application/octet-stream"},
}

// parseTime lit une date RFC 3339 optionnelle.
func parseTime(name, v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("paramètre %s invalide %q : RFC 3339 attendu", name, v)
	}
	return t, nil
}

// parseInt lit un entier >= 0 optionnel.
func parseInt(name, v string, def int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("paramètre %s invalide %q : entier >= 0 attendu", name, v)
	}
	return n, nil
}

// validProtocols liste les valeurs exactes acceptées par le filtre protocol.
var validProtocols = []string{"ipp", "ipps", "lpd", "raw"}

func (s *server) listJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := job.Filter{
		Printer:  q.Get("printer"),
		Language: q.Get("language"),
		Status:   job.Status(q.Get("status")),
		Protocol: q.Get("protocol"),
	}
	if f.Protocol != "" && !slices.Contains(validProtocols, f.Protocol) {
		writeError(
			w,
			http.StatusBadRequest,
			"bad_request",
			fmt.Sprintf("paramètre protocol invalide %q : ipp, ipps, lpd ou raw attendu", f.Protocol),
		)
		return
	}
	var err error
	if f.Since, err = parseTime("since", q.Get("since")); err == nil {
		f.Until, err = parseTime("until", q.Get("until"))
	}
	if err == nil {
		f.Limit, err = parseInt("limit", q.Get("limit"), defaultLimit)
	}
	if err == nil {
		f.Offset, err = parseInt("offset", q.Get("offset"), 0)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if f.Limit == 0 || f.Limit > maxLimit {
		f.Limit = maxLimit
	}
	jobs, total, err := s.Jobs.List(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	if jobs == nil {
		jobs = []job.Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "jobs": jobs})
}

func (s *server) getJob(w http.ResponseWriter, r *http.Request) {
	j, err := s.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *server) deleteJob(w http.ResponseWriter, r *http.Request) {
	if err := s.Jobs.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) deleteAllJobs(w http.ResponseWriter, r *http.Request) {
	if err := s.Jobs.DeleteAll(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) jobRaw(w http.ResponseWriter, r *http.Request) {
	j, err := s.Jobs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	rc, err := s.Jobs.OpenRaw(j.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	t, ok := rawTypes[j.Language]
	if !ok {
		t = rawTypes[printer.LangBinary]
	}
	w.Header().Set("Content-Type", t.mime)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, j.ID, t.ext))
	// Copie en flux : le blob (jusqu'à 256 Mio) n'est jamais chargé en mémoire.
	_, _ = io.Copy(w, rc)
}

func (s *server) waitJob(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	timeout := defaultWait
	if v := q.Get("timeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("paramètre timeout invalide %q : durée attendue (ex. 30s)", v))
			return
		}
		timeout = d
	}
	timeout = min(timeout, maxWait)
	since := time.Now()
	if v := q.Get("since"); v != "" {
		t, err := parseTime("since", v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		since = t
	}
	f := job.Filter{
		Printer:  q.Get("printer"),
		Language: q.Get("language"),
		Status:   job.Status(q.Get("status")),
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	j, err := s.Jobs.Wait(ctx, f, since)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, j)
	case r.Context().Err() != nil:
		// Client parti : rien à répondre.
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusRequestTimeout, errorBody{Error: "timeout"})
	default:
		writeErr(w, err)
	}
}
