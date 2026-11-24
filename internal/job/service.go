package job

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/printpit/printpit/internal/detect"
	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/render/pdfinfo"
)

// Store est la persistance dont le service a besoin (implémentée par internal/store).
type Store interface {
	WriteRaw(id string, r io.Reader, max int64) (int64, bool, error)
	OpenRaw(id string) (io.ReadCloser, error)
	InsertJob(ctx context.Context, j Job) error
	UpdateJob(ctx context.Context, j Job) error
	GetJob(ctx context.Context, id string) (Job, error)
	ListJobs(ctx context.Context, f Filter) ([]Job, int, error)
	DeleteJob(ctx context.Context, id string) error
	DeleteAllJobs(ctx context.Context) error
	MaxNumber(ctx context.Context) (int64, error)
	GetJobByNumber(ctx context.Context, n int64) (Job, error)
	UpdateJobIfStatus(ctx context.Context, j Job, from Status) (bool, error)
	RemoveRaw(id string) error
	SetRenderResult(ctx context.Context, id, status, renderErr string, pages int) (Job, error)
	OpenPage(id string, n int) (io.ReadCloser, error)
}

// Renderer est la file de rendu vue du service : elle dit quels langages ont
// un rendu serveur et reçoit les travaux à rendre (implémentée par render.Queue).
type Renderer interface {
	Renderable(lang printer.Language) bool
	Enqueue(id string)
}

// ErrNotCancelable signale l'annulation d'un travail qui n'est pas retenu.
var ErrNotCancelable = errors.New("seul un travail retenu peut être annulé")

// ErrIncomplete signale un flux de document interrompu en lecture (client
// déconnecté, corps tronqué, compression invalide). Ingest enregistre alors
// tout de même le travail, rejeté, avec les octets reçus ; l'erreur enveloppe
// la cause.
var ErrIncomplete = errors.New("flux du document interrompu")

// AbortError est l'erreur de lecture qu'un protocole place en fin de corps pour
// signaler un travail abandonné (et non une coupure du flux) : Ingest suit le
// chemin ErrIncomplete, avec le motif « <Reason> après N octets ».
type AbortError struct{ Reason string }

func (e *AbortError) Error() string { return e.Reason }

// readRecorder mémorise la première erreur de lecture du corps (hors io.EOF),
// pour distinguer une coupure du flux d'une erreur de disque.
type readRecorder struct {
	r   io.Reader
	err error
}

func (rr *readRecorder) Read(p []byte) (int, error) {
	n, err := rr.r.Read(p)
	if err != nil && err != io.EOF && rr.err == nil {
		rr.err = err
	}
	return n, err
}

// PrinterLookup donne accès aux imprimantes et à la levée de leurs pannes.
type PrinterLookup interface {
	Get(slug string) (printer.Printer, bool)
	OnFaultCleared(func(slug string))
}

// IngestRequest décrit un travail reçu par un protocole.
type IngestRequest struct {
	PrinterSlug, Protocol, ClientAddr, DeclaredFormat string
	Attributes                                        map[string]string
	Body                                              io.Reader
	Fault                                             *printer.Fault // panne déjà consommée par le protocole (nil = aucune)
	Number                                            int64          // numéro déjà réservé par le protocole (0 = attribuer automatiquement)
}

// pdfPageCount compte les pages d'un PDF capturé (remplaçable en test).
var pdfPageCount = pdfinfo.PageCount

// Service gère le cycle de vie des travaux capturés.
type Service struct {
	store    Store
	printers PrinterLookup
	bus      *events.Bus
	maxSize  int64
	now      func() time.Time
	renderer Renderer // nil : aucun rendu

	lastNumber atomic.Int64 // dernier numéro attribué
	seedMu     sync.Mutex
	seeded     bool

	entropyMu sync.Mutex
	entropy   *ulid.MonotonicEntropy
}

// NewService crée le service et s'abonne à la levée des pannes pour libérer
// les travaux retenus.
func NewService(st Store, printers PrinterLookup, bus *events.Bus, maxSize int64, now func() time.Time) *Service {
	s := &Service{
		store:    st,
		printers: printers,
		bus:      bus,
		maxSize:  maxSize,
		now:      now,
		entropy:  ulid.Monotonic(rand.Reader, 0),
	}
	printers.OnFaultCleared(func(slug string) {
		// Pas de contexte disponible dans le callback : l'erreur est journalisée.
		if err := s.ReleaseHeld(context.Background(), slug); err != nil {
			slog.Default().Error("libération des travaux retenus impossible", "slug", slug, "err", err)
		}
	})
	return s
}

// SetRenderer branche la file de rendu ; à appeler avant toute réception.
func (s *Service) SetRenderer(r Renderer) {
	s.renderer = r
}

// Init amorce le compteur de numéros à partir du plus grand numéro en base.
// Facultatif : ReserveNumber et Ingest l'appellent paresseusement au premier
// usage ; l'appeler au démarrage permet seulement de détecter l'erreur tôt.
func (s *Service) Init(ctx context.Context) error {
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	if s.seeded {
		return nil
	}
	n, err := s.store.MaxNumber(ctx)
	if err != nil {
		return fmt.Errorf("lecture du dernier numéro de travail : %w", err)
	}
	s.lastNumber.Store(n)
	s.seeded = true
	return nil
}

// ReserveNumber réserve atomiquement le prochain numéro de travail (à passer
// ensuite dans IngestRequest.Number). Un numéro réservé puis non utilisé laisse
// un trou. Renvoie une erreur si l'amorçage depuis la base échoue.
func (s *Service) ReserveNumber(ctx context.Context) (int64, error) {
	if err := s.Init(ctx); err != nil {
		return 0, err
	}
	return s.lastNumber.Add(1), nil
}

// newID produit un ULID monotone (sûr en concurrence).
func (s *Service) newID(t time.Time) (string, error) {
	s.entropyMu.Lock()
	defer s.entropyMu.Unlock()
	id, err := ulid.New(ulid.Timestamp(t), s.entropy)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// faultOutcome traduit une panne en statut et motif.
func faultOutcome(f *printer.Fault) (Status, string) {
	if f == nil {
		return StatusCompleted, ""
	}
	switch f.Type {
	case printer.FaultMediaEmpty:
		return StatusHeld, "Papier vide"
	case printer.FaultDoorOpen:
		return StatusHeld, "Capot ouvert"
	case printer.FaultPaused:
		return StatusHeld, "En pause"
	case printer.FaultReject:
		reason := "Refusé (panne simulée)"
		if f.IPPStatus != "" {
			reason += " : " + f.IPPStatus
		}
		return StatusRejected, reason
	}
	return StatusCompleted, ""
}

// Ingest conserve le corps reçu, détecte son langage, applique la panne
// éventuelle, enregistre le travail et publie job.created.
func (s *Service) Ingest(ctx context.Context, req IngestRequest) (Job, error) {
	received := s.now()
	number := req.Number
	if number <= 0 {
		var err error
		if number, err = s.ReserveNumber(ctx); err != nil {
			return Job{}, err
		}
	}
	id, err := s.newID(received)
	if err != nil {
		return Job{}, fmt.Errorf("génération de l'identifiant : %w", err)
	}

	body := &readRecorder{r: req.Body}
	size, truncated, err := s.store.WriteRaw(id, body, s.maxSize)
	var readErr error
	if err != nil {
		if body.err == nil || !errors.Is(err, body.err) {
			// Erreur de disque : rien n'est enregistré, le blob partiel est supprimé.
			return Job{}, s.discardRaw(id, err)
		}
		readErr = body.err
	}

	// Relecture du blob conservé pour la détection.
	rc, err := s.store.OpenRaw(id)
	if err != nil {
		return Job{}, s.discardRaw(id, err)
	}
	defer rc.Close()
	head, err := io.ReadAll(io.LimitReader(rc, 4096))
	if err != nil {
		return Job{}, s.discardRaw(id, err)
	}
	lang := detect.Language(head, req.DeclaredFormat)
	pages := 0
	switch lang {
	case printer.LangZPL:
		rest, err := io.ReadAll(rc)
		if err != nil {
			return Job{}, s.discardRaw(id, err)
		}
		pages = detect.ZPLLabels(append(head, rest...))
	case printer.LangPDF:
		// Le blob est un fichier : lecture aléatoire sur ce qui a été conservé
		// (y compris un PDF tronqué). Une erreur ou une panique du comptage
		// laisse Pages à 0.
		if ra, ok := rc.(io.ReaderAt); ok {
			pages = countPDFPages(id, ra, size)
		} else {
			slog.Default().Debug("comptage des pages PDF impossible : blob sans accès aléatoire", "job", id)
		}
	}

	renderable := s.renderer != nil && s.renderer.Renderable(lang)
	renderStatus := RenderNone
	if renderable {
		renderStatus = RenderPending
	}

	status, reason := faultOutcome(req.Fault)
	switch {
	case readErr != nil:
		status = StatusRejected
		reason = fmt.Sprintf("Flux interrompu après %d octets : %v", size, readErr)
		if ab := (*AbortError)(nil); errors.As(readErr, &ab) {
			reason = fmt.Sprintf("%s après %d octets", ab.Reason, size)
		}
		// Le client parti a pu annuler le contexte : l'enregistrement doit aboutir.
		ctx = context.WithoutCancel(ctx)
	case truncated:
		status = StatusRejected
		reason = fmt.Sprintf("Travail trop volumineux (> %d octets), contenu tronqué", s.maxSize)
	}

	j := Job{
		ID:             id,
		Number:         number,
		PrinterSlug:    req.PrinterSlug,
		Protocol:       req.Protocol,
		ClientAddr:     req.ClientAddr,
		Language:       lang,
		DeclaredFormat: req.DeclaredFormat,
		Size:           size,
		Truncated:      truncated,
		Pages:          pages,
		Status:         status,
		Reason:         reason,
		Attributes:     req.Attributes,
		Renderable:     renderable,
		RenderStatus:   renderStatus,
		ReceivedAt:     received,
	}
	if status != StatusHeld {
		done := s.now()
		j.CompletedAt = &done
	}

	if err := s.store.InsertJob(ctx, j); err != nil {
		return Job{}, s.discardRaw(id, err)
	}
	s.bus.Publish(events.Event{Type: events.JobCreated, Data: j})
	if renderable {
		s.renderer.Enqueue(id)
	}
	if readErr != nil {
		return j, fmt.Errorf("%w : %w", ErrIncomplete, readErr)
	}

	// La panne a pu être levée pendant la lecture du corps, avant l'insertion :
	// ReleaseHeld n'aurait alors rien trouvé. On revérifie et on libère (idempotent).
	if status == StatusHeld && !s.stillHolding(req.PrinterSlug) {
		if err := s.ReleaseHeld(ctx, req.PrinterSlug); err != nil {
			return j, err
		}
		if cur, err := s.store.GetJob(ctx, id); err == nil {
			j = cur
		}
	}
	return j, nil
}

// discardRaw supprime le blob d'un travail non enregistré et renvoie cause.
func (s *Service) discardRaw(id string, cause error) error {
	if err := s.store.RemoveRaw(id); err != nil {
		slog.Default().Error("suppression du blob orphelin impossible", "job", id, "err", err)
	}
	return cause
}

// stillHolding indique si l'imprimante a encore une panne qui retient les travaux.
func (s *Service) stillHolding(slug string) bool {
	p, ok := s.printers.Get(slug)
	if !ok || p.Fault == nil {
		return false
	}
	switch p.Fault.Type {
	case printer.FaultMediaEmpty, printer.FaultDoorOpen, printer.FaultPaused:
		return true
	}
	return false
}

// ReleaseHeld passe en completed les travaux retenus d'une imprimante.
func (s *Service) ReleaseHeld(ctx context.Context, printerSlug string) error {
	held, _, err := s.store.ListJobs(ctx, Filter{Printer: printerSlug, Status: StatusHeld})
	if err != nil {
		return err
	}
	var errs []error
	for _, j := range held {
		done := s.now()
		j.Status = StatusCompleted
		j.Reason = ""
		j.CompletedAt = &done
		// Transition conditionnelle : un Cancel concurrent a pu passer avant.
		applied, err := s.store.UpdateJobIfStatus(ctx, j, StatusHeld)
		if err != nil {
			// On continue : un travail en échec ne doit pas bloquer les autres.
			errs = append(errs, fmt.Errorf("travail %s : %w", j.ID, err))
			continue
		}
		if !applied {
			continue
		}
		s.bus.Publish(events.Event{Type: events.JobUpdated, Data: j})
	}
	return errors.Join(errs...)
}

// matches indique si un travail correspond au filtre et à la date plancher.
func matches(j Job, f Filter, since time.Time) bool {
	if f.Printer != "" && j.PrinterSlug != f.Printer {
		return false
	}
	if f.Language != "" && string(j.Language) != f.Language {
		return false
	}
	if f.Status != "" && j.Status != f.Status {
		return false
	}
	return !j.ReceivedAt.Before(since)
}

// Wait rend le premier travail correspondant reçu à partir de since (déjà
// présent ou à venir). Le bus est écouté avant d'interroger le store afin de
// ne rien manquer.
func (s *Service) Wait(ctx context.Context, f Filter, since time.Time) (Job, error) {
	ch, cancel := s.bus.Subscribe(64)
	defer cancel()

	q := f
	q.Since = since
	q.Until = time.Time{}
	q.Limit, q.Offset = 0, 0
	existing, _, err := s.store.ListJobs(ctx, q)
	if err != nil {
		return Job{}, err
	}
	if n := len(existing); n > 0 {
		// Tri décroissant côté store : le plus ancien est le dernier.
		return existing[n-1], nil
	}

	for {
		select {
		case <-ctx.Done():
			return Job{}, ctx.Err()
		case e, ok := <-ch:
			if !ok {
				return Job{}, context.Canceled
			}
			// JobUpdated : un travail retenu puis libéré peut correspondre (ex. status=completed).
			if e.Type != events.JobCreated && e.Type != events.JobUpdated {
				continue
			}
			if j, ok := e.Data.(Job); ok && matches(j, f, since) {
				return j, nil
			}
		}
	}
}

// Get rend un travail par identifiant.
func (s *Service) Get(ctx context.Context, id string) (Job, error) {
	return s.store.GetJob(ctx, id)
}

// GetByNumber rend un travail par numéro (job-id IPP, numéro LPD).
func (s *Service) GetByNumber(ctx context.Context, n int64) (Job, error) {
	return s.store.GetJobByNumber(ctx, n)
}

// Cancel annule un travail retenu (statut canceled) et publie job.updated.
// Un travail dans un autre état renvoie ErrNotCancelable.
func (s *Service) Cancel(ctx context.Context, id string) error {
	j, err := s.store.GetJob(ctx, id)
	if err != nil {
		return err
	}
	if j.Status != StatusHeld {
		return fmt.Errorf("travail %s (%s) : %w", id, j.Status, ErrNotCancelable)
	}
	done := s.now()
	j.Status = StatusCanceled
	j.Reason = "Annulé par l'utilisateur"
	j.CompletedAt = &done
	// Transition conditionnelle : si ReleaseHeld l'a libéré entre-temps, échec.
	applied, err := s.store.UpdateJobIfStatus(ctx, j, StatusHeld)
	if err != nil {
		return err
	}
	if !applied {
		return fmt.Errorf("travail %s : %w", id, ErrNotCancelable)
	}
	s.bus.Publish(events.Event{Type: events.JobUpdated, Data: j})
	return nil
}

// List rend les travaux filtrés et le total.
func (s *Service) List(ctx context.Context, f Filter) ([]Job, int, error) {
	return s.store.ListJobs(ctx, f)
}

// Delete supprime un travail et publie job.deleted.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.store.DeleteJob(ctx, id); err != nil {
		return err
	}
	s.bus.Publish(events.Event{Type: events.JobDeleted, Data: id})
	return nil
}

// DeleteAll supprime tous les travaux et publie jobs.cleared.
func (s *Service) DeleteAll(ctx context.Context) error {
	if err := s.store.DeleteAllJobs(ctx); err != nil {
		return err
	}
	s.bus.Publish(events.Event{Type: events.JobsCleared})
	return nil
}

// FinishRender enregistre l'issue d'un rendu : RenderStatus (done, ou failed si
// failed), RenderError et Pages (seulement si le travail n'a pas encore de
// compte de pages et pages > 0), sans toucher aux autres champs ; publie
// job.updated. Un travail supprimé entre-temps n'est pas recréé (nil).
func (s *Service) FinishRender(ctx context.Context, id string, pages int, renderErr string, failed bool) error {
	status := RenderDone
	if failed {
		status = RenderFailed
	}
	j, err := s.store.SetRenderResult(ctx, id, status, renderErr, pages)
	if errors.Is(err, printer.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	s.bus.Publish(events.Event{Type: events.JobUpdated, Data: j})
	return nil
}

// OpenPage ouvre l'aperçu PNG de la page n (à partir de 1) ; à fermer par l'appelant.
func (s *Service) OpenPage(id string, n int) (io.ReadCloser, error) {
	return s.store.OpenPage(id, n)
}

// OpenRaw ouvre le blob brut conservé d'un travail ; à fermer par l'appelant.
func (s *Service) OpenRaw(id string) (io.ReadCloser, error) {
	return s.store.OpenRaw(id)
}

// countPDFPages compte les pages du PDF capturé id. Une erreur ou une panique
// du compteur (entrée hostile) donne 0 : le brut est déjà écrit et le travail
// doit être enregistré, et une panique sur le chemin de capture Raw/LPD ferait
// tomber le processus.
func countPDFPages(id string, ra io.ReaderAt, size int64) (pages int) {
	defer func() {
		if v := recover(); v != nil {
			pages = 0
			slog.Default().Warn("comptage des pages PDF : panique interceptée", "job", id, "panique", v, "pile", string(debug.Stack()))
		}
	}()
	n, err := pdfPageCount(ra, size)
	if err != nil {
		slog.Default().Debug("comptage des pages PDF impossible", "job", id, "err", err)
		return 0
	}
	return n
}
