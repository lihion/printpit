package api

import (
	"encoding/json"
	"net/http"

	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/raw"
)

// printerView aplatit l'imprimante (struct embarquée) et ajoute l'état du listener.
type printerView struct {
	printer.Printer
	Listener raw.ListenerStatus `json:"listener"`
}

func (s *server) view(p printer.Printer) printerView {
	v := printerView{Printer: p}
	if s.Raw != nil {
		v.Listener = s.Raw.Status(p.Slug)
	}
	return v
}

func (s *server) listPrinters(w http.ResponseWriter, r *http.Request) {
	list := s.Printers.List()
	out := make([]printerView, 0, len(list))
	for _, p := range list {
		out = append(out, s.view(p))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) getPrinter(w http.ResponseWriter, r *http.Request) {
	p, ok := s.Printers.Get(r.PathValue("slug"))
	if !ok {
		writeErr(w, printer.ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, s.view(p))
}

func (s *server) createPrinter(w http.ResponseWriter, r *http.Request) {
	var entry map[string]any
	if err := decodeBody(r, &entry); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := printer.FromPreset(entry)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	created, err := s.Printers.Create(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.view(created))
}

func (s *server) updatePrinter(w http.ResponseWriter, r *http.Request) {
	// « listener » (état en lecture seule, renvoyé par GET) est accepté et ignoré
	// pour qu'un GET puis un PUT du même document fonctionne.
	var body struct {
		printer.Printer
		Listener json.RawMessage `json:"listener"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	updated, err := s.Printers.Update(r.Context(), r.PathValue("slug"), body.Printer)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(updated))
}

func (s *server) deletePrinter(w http.ResponseWriter, r *http.Request) {
	if err := s.Printers.Delete(r.Context(), r.PathValue("slug")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) setFault(w http.ResponseWriter, r *http.Request) {
	var f printer.Fault
	if err := decodeBody(r, &f); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, err := s.Printers.SetFault(r.Context(), r.PathValue("slug"), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(p))
}

func (s *server) clearFault(w http.ResponseWriter, r *http.Request) {
	p, err := s.Printers.ClearFault(r.Context(), r.PathValue("slug"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(p))
}
