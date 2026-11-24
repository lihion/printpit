package render

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
)

// errAbandoned refuse les pages d'un moteur abandonné (délai dépassé, arrêt).
var errAbandoned = errors.New("rendu abandonné")

// QueueOptions règle la file de rendu.
type QueueOptions struct {
	Workers  int           // rendus simultanés
	Timeout  time.Duration // délai maximal d'un rendu
	MaxPages int           // pages rendues au plus par travail
	DPI      int           // résolution maximale des aperçus
}

// Queue exécute les rendus en arrière-plan, Workers à la fois.
type Queue struct {
	reg      *Registry
	jobs     *job.Service
	printers *printer.Service
	st       *store.Store
	opt      QueueOptions
	logger   *slog.Logger

	// File d'identifiants non bornée (un identifiant par travail « pending ») :
	// aucun travail n'est laissé « pending » faute de place. wake réveille un
	// worker ; chaque worker qui retire un identifiant réveille le suivant
	// s'il en reste.
	mu      sync.Mutex
	pending []string
	queued  map[string]struct{} // en file ou en cours : évite deux rendus simultanés d'un même travail
	wake    chan struct{}
}

// NewQueue crée la file ; elle ne rend rien avant Run.
func NewQueue(reg *Registry, jobs *job.Service, printers *printer.Service, st *store.Store, opt QueueOptions, logger *slog.Logger) *Queue {
	if logger == nil {
		logger = slog.Default()
	}
	opt.Workers = max(opt.Workers, 1)
	return &Queue{
		reg:      reg,
		jobs:     jobs,
		printers: printers,
		st:       st,
		opt:      opt,
		logger:   logger,
		queued:   map[string]struct{}{},
		wake:     make(chan struct{}, 1),
	}
}

// Renderable indique si un moteur est enregistré pour ce langage.
func (q *Queue) Renderable(lang printer.Language) bool { return q.reg.Renderable(lang) }

// Enqueue met un travail en file sans bloquer (file non bornée).
func (q *Queue) Enqueue(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.queued[id]; ok {
		return
	}
	q.queued[id] = struct{}{}
	q.pending = append(q.pending, id)
	q.signal()
}

// signal réveille un worker sans bloquer ; q.mu doit être tenu.
func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// pop retire le plus ancien identifiant en file ; ok vaut false si la file est vide.
func (q *Queue) pop() (id string, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return "", false
	}
	id = q.pending[0]
	q.pending[0] = ""
	q.pending = q.pending[1:]
	if len(q.pending) == 0 {
		q.pending = nil // libère le tableau sous-jacent
	} else {
		q.signal()
	}
	return id, true
}

// release retire un travail de l'ensemble « en file ou en cours ».
func (q *Queue) release(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.queued, id)
}

// Run démarre les workers, remet en file les travaux « pending » (rendus
// interrompus par un arrêt) puis rend les travaux jusqu'à l'annulation de ctx.
// Un moteur abandonné n'est pas attendu.
func (q *Queue) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for range q.opt.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.worker(ctx)
		}()
	}
	q.requeuePending(ctx)
	wg.Wait()
	return nil
}

// requeuePending remet en file, du plus ancien au plus récent, les travaux
// dont le rendu n'a pas abouti.
func (q *Queue) requeuePending(ctx context.Context) {
	pending, _, err := q.jobs.List(ctx, job.Filter{RenderStatus: job.RenderPending})
	if err != nil {
		if ctx.Err() == nil {
			q.logger.Error("liste des rendus en attente impossible", "erreur", err)
		}
		return
	}
	if len(pending) > 0 {
		q.logger.Info("reprise des rendus en attente", "nombre", len(pending))
	}
	// Tri décroissant côté store : on parcourt depuis la fin.
	for i := len(pending) - 1; i >= 0 && ctx.Err() == nil; i-- {
		q.Enqueue(pending[i].ID)
	}
}

func (q *Queue) worker(ctx context.Context) {
	for ctx.Err() == nil {
		id, ok := q.pop()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-q.wake:
			}
			continue
		}
		q.process(ctx, id)
		q.release(id)
	}
}

// outcome est l'issue d'un rendu à enregistrer.
type outcome struct {
	pages  int
	msg    string
	failed bool
}

// process rend un travail « pending » et enregistre l'issue.
func (q *Queue) process(ctx context.Context, id string) {
	j, err := q.jobs.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
			q.logger.Error("lecture du travail à rendre impossible", "travail", id, "erreur", err)
		}
		return
	}
	if j.RenderStatus != job.RenderPending {
		return
	}
	rd, ok := q.reg.get(j.Language)
	if !ok {
		q.finish(ctx, id, outcome{msg: fmt.Sprintf("aucun moteur de rendu pour le langage %s", j.Language), failed: true})
		return
	}
	// Pas de pages résiduelles d'un essai interrompu.
	if err := q.st.RemoveRender(id); err != nil {
		q.finish(ctx, id, outcome{msg: fmt.Sprintf("nettoyage du rendu précédent impossible : %v", err), failed: true})
		return
	}

	res, ok := q.renderJob(ctx, rd, j)
	if !ok {
		return // arrêt de Printpit : le travail reste « pending », repris au démarrage
	}
	if res.failed {
		// Un rendu échoué n'expose aucune page ; le brut, lui, reste intact.
		if err := q.st.RemoveRender(id); err != nil {
			q.logger.Error("suppression des pages d'un rendu échoué impossible", "travail", id, "erreur", err)
		}
	}
	q.finish(ctx, id, res)
}

// renderJob exécute le moteur sous délai et traduit son résultat ; ok vaut
// false si ctx a été annulé (arrêt) avant la fin.
func (q *Queue) renderJob(ctx context.Context, rd Renderer, j job.Job) (_ outcome, ok bool) {
	p, _ := q.printers.Get(j.PrinterSlug)
	em := &emitter{st: q.st, id: j.ID, max: q.opt.MaxPages}
	// Fermé dans tous les cas : un moteur abandonné ne peut plus écrire de page.
	defer em.closed.Store(true)

	rctx, cancel := context.WithTimeout(ctx, q.opt.Timeout)
	defer cancel()
	in := Input{
		Job:      j,
		Printer:  p,
		Open:     func() (io.ReadCloser, error) { return q.st.OpenRaw(j.ID) },
		DPI:      q.opt.DPI,
		MaxPages: q.opt.MaxPages,
	}
	result := make(chan error, 1) // tamponné : un moteur abandonné ne bloque pas
	go func() {
		defer func() {
			if v := recover(); v != nil {
				q.logger.Debug("pile de la panique du moteur de rendu", "travail", j.ID, "pile", string(debug.Stack()))
				result <- fmt.Errorf("erreur interne du moteur de rendu : %v", v)
			}
		}()
		result <- rd.Render(rctx, in, em)
	}()

	var err error
	timedOut := false
	select {
	case err = <-result:
		timedOut = err != nil && errors.Is(rctx.Err(), context.DeadlineExceeded)
	case <-rctx.Done():
		// Le moteur a pu finir à l'instant même : un succès n'est pas un délai.
		select {
		case err = <-result:
			timedOut = err != nil && errors.Is(rctx.Err(), context.DeadlineExceeded)
		default:
			timedOut = true
		}
	}
	if ctx.Err() != nil {
		em.closed.Store(true)
		return outcome{}, false
	}
	if timedOut {
		em.closed.Store(true)
		msg := fmt.Sprintf("Délai de rendu dépassé (%s)", q.opt.Timeout)
		q.logger.Warn("rendu abandonné", "travail", j.ID, "langage", j.Language, "erreur", msg)
		return outcome{msg: msg, failed: true}, true
	}

	pages, limited := em.result()
	var warn *Warning
	switch {
	case limited || errors.Is(err, ErrMaxPages):
		msg := fmt.Sprintf("Rendu limité aux %d premières pages", q.opt.MaxPages)
		if errors.As(err, &warn) {
			msg += " ; " + warn.Msg
		}
		return outcome{pages: pages, msg: msg}, true
	case errors.As(err, &warn):
		return outcome{pages: pages, msg: warn.Msg}, true
	case err != nil:
		q.logger.Info("rendu échoué", "travail", j.ID, "langage", j.Language, "erreur", err)
		return outcome{msg: err.Error(), failed: true}, true
	}
	return outcome{pages: pages}, true
}

// finish enregistre l'issue ; un travail supprimé entre-temps est ignoré.
func (q *Queue) finish(ctx context.Context, id string, res outcome) {
	if err := q.jobs.FinishRender(ctx, id, res.pages, res.msg, res.failed); err != nil && ctx.Err() == nil {
		q.logger.Error("enregistrement du rendu impossible", "travail", id, "erreur", err)
	}
}

// emitter écrit les pages d'un rendu dans le store, dans l'ordre.
type emitter struct {
	st  *store.Store
	id  string
	max int

	mu      sync.Mutex
	pages   int  // pages écrites
	limited bool // une page a été refusée au-delà du plafond

	closed atomic.Bool // rendu terminé ou abandonné : plus aucune écriture
}

// next renvoie le numéro de la prochaine page ; e.mu doit être tenu.
func (e *emitter) next() (int, error) {
	if e.closed.Load() {
		return 0, errAbandoned
	}
	if e.pages >= e.max {
		e.limited = true
		return 0, ErrMaxPages
	}
	return e.pages + 1, nil
}

// PNG ajoute une page déjà encodée.
func (e *emitter) PNG(r io.Reader) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	n, err := e.next()
	if err != nil {
		return err
	}
	if err := e.st.WritePageIf(e.id, n, guardedReader{r: r, closed: &e.closed}, e.open); err != nil {
		return err
	}
	e.pages = n
	return nil
}

// Image ajoute une page encodée en PNG à la volée (sans tampon complet).
func (e *emitter) Image(img image.Image) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	n, err := e.next()
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	encoded := make(chan struct{})
	go func() {
		defer close(encoded)
		pw.CloseWithError(png.Encode(pw, img))
	}()
	err = e.st.WritePageIf(e.id, n, guardedReader{r: pr, closed: &e.closed}, e.open)
	// Débloque l'encodeur si l'écriture s'est arrêtée avant la fin ; on
	// l'attend pour que le moteur puisse réutiliser img au retour.
	pr.CloseWithError(errAbandoned)
	<-encoded
	if err != nil {
		return err
	}
	e.pages = n
	return nil
}

// open indique si le rendu accepte encore des pages ; revérifié par le store
// au moment de publier, sous le verrou des suppressions.
func (e *emitter) open() bool { return !e.closed.Load() }

// result renvoie le nombre de pages écrites et si le plafond a été atteint.
func (e *emitter) result() (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pages, e.limited
}

// guardedReader interrompt l'écriture d'une page dès que le rendu est fermé.
type guardedReader struct {
	r      io.Reader
	closed *atomic.Bool
}

func (g guardedReader) Read(p []byte) (int, error) {
	if g.closed.Load() {
		return 0, errAbandoned
	}
	return g.r.Read(p)
}
