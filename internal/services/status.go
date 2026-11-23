// Package services suit l'état des services réseau (IPP, LPD, SNMP, mDNS).
package services

import "sync"

// Noms des services suivis.
var Names = []string{"ipp", "lpd", "snmp", "mdns"}

// Status décrit l'état d'un service réseau.
type Status struct {
	Enabled   bool   `json:"enabled"`
	Listening bool   `json:"listening"`
	Addr      string `json:"addr,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Registry conserve l'état courant de chaque service ; sûr en concurrence.
type Registry struct {
	mu sync.Mutex
	m  map[string]Status
}

// NewRegistry crée un registre vide.
func NewRegistry() *Registry {
	return &Registry{m: map[string]Status{}}
}

// Set enregistre l'état du service name.
func (r *Registry) Set(name string, st Status) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[name] = st
}

// Snapshot renvoie une copie contenant toujours les quatre services
// (désactivés tant qu'ils n'ont pas été renseignés).
func (r *Registry) Snapshot() map[string]Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]Status, len(Names))
	for _, n := range Names {
		out[n] = r.m[n]
	}
	return out
}
