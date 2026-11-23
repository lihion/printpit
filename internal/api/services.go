package api

import (
	"net/http"

	"github.com/printpit/printpit/internal/services"
)

// listServices renvoie l'état des services réseau (ipp, lpd, snmp, mdns).
func (s *server) listServices(w http.ResponseWriter, r *http.Request) {
	reg := s.Services
	if reg == nil {
		reg = services.NewRegistry()
	}
	writeJSON(w, http.StatusOK, reg.Snapshot())
}
