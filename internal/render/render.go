// Package render produit les aperçus PNG des travaux capturés : un registre de
// moteurs par langage et une file asynchrone qui les exécute.
package render

import (
	"context"
	"errors"
	"image"
	"io"
	"sync"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

// ErrMaxPages est renvoyée par l'Emitter au-delà de QueueOptions.MaxPages : le
// moteur doit s'arrêter ; le rendu est alors « done » avec les pages produites.
var ErrMaxPages = errors.New("nombre maximal de pages rendues atteint")

// Warning est l'erreur qu'un moteur renvoie, après avoir émis ses pages, pour
// signaler un avertissement non bloquant : le rendu reste « done » avec les
// pages produites et le message devient renderError.
type Warning struct{ Msg string }

func (w *Warning) Error() string { return w.Msg }

// Input est ce que reçoit un moteur pour rendre un travail.
type Input struct {
	Job      job.Job
	Printer  printer.Printer               // zéro si l'imprimante a été supprimée
	Open     func() (io.ReadCloser, error) // ouvre le brut en lecture (jamais en écriture)
	DPI      int                           // résolution maximale des aperçus
	MaxPages int                           // pages rendues au plus (plafond de la file)
}

// Emitter reçoit les pages produites par un moteur ; chaque appel ajoute une
// page. Au-delà du plafond, il renvoie ErrMaxPages.
type Emitter interface {
	Image(img image.Image) error // page à encoder en PNG
	PNG(r io.Reader) error       // page déjà encodée en PNG
}

// Renderer rend un travail d'un langage donné. Il doit respecter ctx (délai
// de rendu) ; un moteur qui l'ignore est abandonné.
type Renderer interface {
	Render(ctx context.Context, in Input, out Emitter) error
}

// Registry associe un moteur à chaque langage rendu côté serveur.
type Registry struct {
	mu        sync.RWMutex
	renderers map[printer.Language]Renderer
}

// NewRegistry crée un registre vide.
func NewRegistry() *Registry {
	return &Registry{renderers: map[printer.Language]Renderer{}}
}

// Register associe (ou remplace) le moteur d'un langage.
func (r *Registry) Register(lang printer.Language, rd Renderer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.renderers[lang] = rd
}

// Renderable indique si un moteur est enregistré pour ce langage.
func (r *Registry) Renderable(lang printer.Language) bool {
	_, ok := r.get(lang)
	return ok
}

func (r *Registry) get(lang printer.Language) (Renderer, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rd, ok := r.renderers[lang]
	return rd, ok
}
