// Package events fournit un bus pub/sub en mémoire pour diffuser les
// changements d'état (travaux, imprimantes) vers les abonnés (SSE, etc.).
package events

import "sync"

// Types d'événements publiés sur le bus.
const (
	JobCreated     = "job.created"
	JobUpdated     = "job.updated"
	JobDeleted     = "job.deleted"
	JobsCleared    = "jobs.cleared"
	PrinterCreated = "printer.created"
	PrinterUpdated = "printer.updated"
	PrinterDeleted = "printer.deleted"
	// PrinterIdentified : Identify-Printer reçu (Data = slug).
	PrinterIdentified = "printer.identified"
)

// Event est un message diffusé sur le bus.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

// Bus distribue chaque événement à tous les abonnés, sans jamais bloquer
// l'émetteur : un abonné dont le tampon est plein perd l'événement.
type Bus struct {
	mu   sync.Mutex
	subs map[int]chan Event
	next int
}

// NewBus crée un bus sans abonné.
func NewBus() *Bus {
	return &Bus{subs: make(map[int]chan Event)}
}

// Publish envoie l'événement à chaque abonné ; envoi non bloquant.
func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ch := range b.subs {
		select {
		case ch <- e:
		default:
			// Abonné trop lent : événement abandonné pour lui.
		}
	}
}

// Subscribe enregistre un abonné avec un tampon de la taille donnée.
// cancel désabonne et ferme le canal ; il peut être appelé plusieurs fois.
func (b *Bus) Subscribe(buffer int) (ch <-chan Event, cancel func()) {
	if buffer < 0 {
		buffer = 0
	}
	c := make(chan Event, buffer)

	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = c
	b.mu.Unlock()

	return c, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
	}
}
