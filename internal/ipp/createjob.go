package ipp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

// defaultPendingTTL est la durée sans activité après laquelle un travail créé
// (Create-Job) est abandonné (multiple-operation-time-out-action = abort-job) :
// il est enregistré rejeté avec les documents déjà reçus.
const defaultPendingTTL = 10 * time.Minute

// drainLimit borne la lecture du corps restant d'un document refusé.
const drainLimit = 16 << 20

// statusCreated est le statut local d'un travail créé et non encore ingéré
// (job-state 3 pending) ; il n'existe jamais dans le magasin.
const statusCreated job.Status = "created"

// pendingJob est un travail créé par Create-Job, en attente de ses documents.
// Les travaux en attente vivent en mémoire : un redémarrage du processus les
// perd (acceptable : le client reçoit alors « inconnu » et renvoie le travail) ;
// NewServer supprime les fichiers temporaires orphelins au démarrage.
type pendingJob struct {
	mu         sync.Mutex // sérialise les requêtes visant ce travail
	number     int64
	slug       string
	scheme     string // protocole de la requête Create-Job ("ipp" ou "ipps")
	client     string // IP du client de la requête Create-Job
	attrs      map[string]string
	path       string
	size       int64 // octets déjà écrits dans le fichier temporaire
	format     string
	created    time.Time
	last       time.Time // dernière activité (protégé par Server.pmu)
	fault      *printer.Fault
	faultTaken bool // panne consommée au premier envoi de document
	closed     bool // retiré de la table (ingéré, annulé ou expiré)
}

// tmpDir est le dossier des fichiers temporaires de documents.
func (s *Server) tmpDir() string { return filepath.Join(s.dataDir, "tmp") }

func (s *Server) createJob(c *call) *goipp.Message {
	ctx := context.WithoutCancel(c.r.Context())
	n, err := s.jobs.ReserveNumber(ctx)
	if err != nil {
		s.logger.Error("réservation du numéro de travail impossible", "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	if err := os.MkdirAll(s.tmpDir(), 0o700); err != nil {
		s.logger.Error("création du dossier temporaire impossible", "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	path := filepath.Join(s.tmpDir(), "ipp-"+strconv.FormatInt(n, 10))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		s.logger.Error("création du fichier temporaire impossible", "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	_ = f.Close()

	now := time.Now()
	pj := &pendingJob{
		number:  n,
		slug:    c.p.Slug,
		scheme:  c.scheme,
		client:  c.client,
		attrs:   requestAttributes(c.req),
		path:    path,
		format:  firstValue(c.req.Operation, "document-format"),
		created: now,
		last:    now,
	}
	s.pmu.Lock()
	s.pending[n] = pj
	s.pmu.Unlock()
	s.logger.Info("travail IPP créé", "slug", c.p.Slug, "numéro", n, "client", c.client)

	resp := c.newResponse(goipp.StatusOk, "")
	resp.Job = filterJobAttrs(s.jobAttributes(c, pj.asJob()), []string{"job-id", "job-uri", "job-state", "job-state-reasons"})
	return resp
}

// asJob présente le travail en attente comme un job.Job (jamais stocké).
func (pj *pendingJob) asJob() job.Job {
	return job.Job{
		Number:      pj.number,
		PrinterSlug: pj.slug,
		Status:      statusCreated,
		Attributes:  pj.attrs,
		ReceivedAt:  pj.created,
	}
}

// pendingAsJob renvoie le travail en attente numéro n de l'imprimante slug.
func (s *Server) pendingAsJob(slug string, n int64) (job.Job, bool) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	pj := s.pending[n]
	if pj == nil || pj.slug != slug {
		return job.Job{}, false
	}
	return pj.asJob(), true
}

// pendingJobs liste, par numéro croissant, les travaux en attente d'une imprimante.
func (s *Server) pendingJobs(slug string) []job.Job {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	var out []job.Job
	for _, pj := range s.pending {
		if pj.slug == slug {
			out = append(out, pj.asJob())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

// removePending retire le travail de la table et supprime son fichier
// temporaire. pj.mu doit être tenu par l'appelant.
func (s *Server) removePending(pj *pendingJob) {
	s.pmu.Lock()
	delete(s.pending, pj.number)
	s.pmu.Unlock()
	pj.closed = true
	if err := os.Remove(pj.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logger.Warn("suppression du fichier temporaire impossible", "chemin", pj.path, "err", err)
	}
}

// cancelPending annule le travail en attente n ; false s'il n'existe pas.
func (s *Server) cancelPending(slug string, n int64) bool {
	s.pmu.Lock()
	pj := s.pending[n]
	s.pmu.Unlock()
	if pj == nil || pj.slug != slug {
		return false
	}
	pj.mu.Lock()
	defer pj.mu.Unlock()
	if pj.closed {
		return false
	}
	s.removePending(pj)
	return true
}

func (s *Server) touch(pj *pendingJob) {
	s.pmu.Lock()
	pj.last = time.Now()
	s.pmu.Unlock()
}

func (s *Server) idleSince(pj *pendingJob) time.Duration {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	return time.Since(pj.last)
}

// sweepPending abandonne les travaux créés restés sans activité plus que
// pendingTTL (abort-job). Un travail dont une requête est en cours est ignoré.
func (s *Server) sweepPending() {
	s.pmu.Lock()
	var candidates []*pendingJob
	for _, pj := range s.pending {
		if time.Since(pj.last) >= s.pendingTTL {
			candidates = append(candidates, pj)
		}
	}
	s.pmu.Unlock()
	for _, pj := range candidates {
		if !pj.mu.TryLock() {
			continue
		}
		if !pj.closed && s.idleSince(pj) >= s.pendingTTL {
			s.abandon(pj)
		}
		pj.mu.Unlock()
	}
}

// errAbandoned termine le corps d'un travail expiré : Ingest l'enregistre
// rejeté (aborted en IPP) avec les octets déjà reçus.
var errAbandoned = &job.AbortError{Reason: "Travail abandonné : dernier document jamais reçu"}

// abandon enregistre le travail expiré, rejeté, avec les documents déjà reçus
// (même sans aucun document : le client l'a vu exister), puis le retire.
// pj.mu doit être tenu par l'appelant.
func (s *Server) abandon(pj *pendingJob) {
	defer s.removePending(pj)
	file, err := os.Open(pj.path)
	if err != nil {
		s.logger.Error("lecture du fichier temporaire impossible, travail expiré perdu",
			"chemin", pj.path, "numéro", pj.number, "err", err)
		return
	}
	defer file.Close()
	attrs := make(map[string]string, len(pj.attrs)+1)
	for k, v := range pj.attrs {
		attrs[k] = v
	}
	if pj.format != "" {
		attrs["document-format"] = pj.format
	}
	j, err := s.jobs.Ingest(context.Background(), job.IngestRequest{
		PrinterSlug:    pj.slug,
		Protocol:       pj.scheme,
		ClientAddr:     pj.client,
		DeclaredFormat: pj.format,
		Attributes:     attrs,
		Body:           io.MultiReader(file, errorReader{errAbandoned}),
		Fault:          pj.fault,
		Number:         pj.number,
	})
	if err != nil && !errors.Is(err, job.ErrIncomplete) {
		s.logger.Error("enregistrement du travail IPP expiré impossible", "slug", pj.slug, "numéro", pj.number, "err", err)
		return
	}
	s.logger.Info("travail IPP créé expiré, enregistré abandonné",
		"slug", pj.slug,
		"numéro", pj.number,
		"job", j.ID,
		"octets reçus", pj.size)
}

// errorReader renvoie toujours la même erreur de lecture.
type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

// removeOrphanTempFiles supprime les fichiers temporaires d'un processus
// précédent. Appelée par NewServer, avant toute requête : aucun travail en
// attente (donc aucun fichier vivant) n'existe encore.
func (s *Server) removeOrphanTempFiles() {
	stale, err := filepath.Glob(filepath.Join(s.tmpDir(), "ipp-*"))
	if err != nil {
		return
	}
	for _, p := range stale {
		if err := os.Remove(p); err == nil {
			s.logger.Info("fichier temporaire IPP orphelin supprimé", "chemin", p)
		}
	}
}

// Run oublie périodiquement les travaux créés expirés, jusqu'à l'annulation
// de ctx. Le balayage a aussi lieu à chaque requête ; Run couvre les périodes
// sans trafic. À lancer dans une goroutine au démarrage du processus.
func (s *Server) Run(ctx context.Context) {
	period := min(max(s.pendingTTL/2, 10*time.Millisecond), time.Minute)
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweepPending()
		}
	}
}

// acquire retrouve et verrouille le travail en attente n (à déverrouiller par
// l'appelant). Un numéro déjà ingéré donne not-possible, un inconnu not-found.
func (s *Server) acquire(c *call, n int64) (*pendingJob, *goipp.Message) {
	s.pmu.Lock()
	pj := s.pending[n]
	s.pmu.Unlock()
	if pj != nil && pj.slug == c.p.Slug {
		pj.mu.Lock()
		if !pj.closed {
			return pj, nil
		}
		pj.mu.Unlock()
	}
	if j, err := s.jobs.GetByNumber(c.r.Context(), n); err == nil && j.PrinterSlug == c.p.Slug {
		return nil, c.newResponse(goipp.StatusErrorNotPossible, "le travail a déjà reçu son dernier document")
	}
	return nil, c.newResponse(goipp.StatusErrorNotFound, "travail inconnu ou expiré")
}

func (s *Server) sendDocument(c *call) *goipp.Message { return s.receive(c, false) }

// closeJob termine un travail créé sans document supplémentaire (PWG 5100.14).
func (s *Server) closeJob(c *call) *goipp.Message { return s.receive(c, true) }

// receive traite Send-Document (closing=false) et Close-Job (closing=true).
func (s *Server) receive(c *call, closing bool) *goipp.Message {
	comp, last := "", true
	if !closing {
		var st goipp.Status
		var ok bool
		if comp, st, ok = checkCompression(c.req); !ok {
			return c.newResponse(st, "compression non prise en charge")
		}
		switch firstValue(c.req.Operation, "last-document") {
		case "true":
		case "false":
			last = false
		default:
			return c.newResponse(goipp.StatusErrorBadRequest, "last-document requis")
		}
	}
	n, errResp := jobNumber(c)
	if errResp != nil {
		return errResp
	}
	pj, errResp := s.acquire(c, n)
	if errResp != nil {
		return errResp
	}
	defer pj.mu.Unlock()
	defer s.touch(pj)

	// Panne consommée une seule fois par travail, au premier envoi. Ensuite,
	// seules les pannes permanentes de transport continuent de s'appliquer.
	var f *printer.Fault
	if !pj.faultTaken {
		f = s.printers.ConsumeFault(c.p.Slug)
	} else if c.p.Fault != nil && !c.p.Fault.Once {
		f = c.p.Fault
	}
	if f != nil && !s.applyTransportFault(c, f) {
		return c.newResponse(goipp.StatusErrorInternal, "")
	}
	if !pj.faultTaken {
		pj.fault, pj.faultTaken = f, true
	}

	var ds *docStream
	if !closing {
		ds = newDocStream(c.body, comp)
		defer ds.Close()
		if v := firstValue(c.req.Operation, "document-format"); v != "" {
			pj.format = v
		}
	}
	reject := pj.fault != nil && pj.fault.Type == printer.FaultReject
	if last || reject {
		return s.finish(c, pj, ds)
	}

	// Document intermédiaire : ajouté au fichier temporaire ; en cas d'erreur
	// le document partiel est retiré et le client peut le renvoyer.
	w, err := os.OpenFile(pj.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		s.logger.Error("ouverture du fichier temporaire impossible", "chemin", pj.path, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	cw := &countingWriter{w: w}
	src := ds.r
	var limit int64
	if s.maxSize > 0 {
		// Un octet de plus que le maximum suffit à détecter le dépassement.
		limit = s.maxSize + 1 - pj.size
		src = io.LimitReader(ds.r, limit)
	}
	_, copyErr := io.Copy(cw, src)
	_ = w.Close()
	if cw.err != nil {
		// Erreur disque : le document partiel est retiré, le travail reste en attente.
		if err := os.Truncate(pj.path, pj.size); err != nil {
			s.logger.Error("troncature du fichier temporaire impossible", "chemin", pj.path, "err", err)
		}
		s.logger.Error("écriture du fichier temporaire impossible", "chemin", pj.path, "err", cw.err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	if copyErr != nil {
		// Flux interrompu ou gzip invalide : le travail est enregistré rejeté
		// avec les octets reçus ; finish relit l'erreur dans ds.
		return s.finish(c, pj, ds)
	}
	pj.size += cw.n
	if limit > 0 && cw.n >= limit {
		// Dépassement de PRINTPIT_MAX_JOB_SIZE : Ingest relit le fichier (max+1
		// octets) et enregistre le travail tronqué, comme Print-Job. Le reste du
		// corps est vidé (borné) pour que le refus parvienne au client.
		resp := s.finish(c, pj, nil)
		_, _ = io.Copy(io.Discard, io.LimitReader(c.body, drainLimit))
		return resp
	}
	resp := c.newResponse(goipp.StatusOk, "")
	resp.Job = filterJobAttrs(s.jobAttributes(c, pj.asJob()), []string{"job-id", "job-uri", "job-state", "job-state-reasons"})
	return resp
}

// countingWriter compte les octets écrits et mémorise l'erreur d'écriture,
// pour distinguer une erreur disque d'une erreur de lecture du flux.
type countingWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.n += int64(n)
	if err != nil && cw.err == nil {
		cw.err = err
	}
	return n, err
}

// finish ingère le fichier temporaire suivi du document en cours (ds, nil pour
// Close-Job) puis retire le travail en attente, quelle que soit l'issue.
func (s *Server) finish(c *call, pj *pendingJob, ds *docStream) *goipp.Message {
	defer s.removePending(pj)

	file, err := os.Open(pj.path)
	if err != nil {
		s.logger.Error("lecture du fichier temporaire impossible", "chemin", pj.path, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	defer file.Close()
	var body io.Reader = file
	if ds != nil {
		body = io.MultiReader(file, ds.r)
	}

	attrs := make(map[string]string, len(pj.attrs)+2)
	for k, v := range pj.attrs {
		attrs[k] = v
	}
	if ds != nil {
		for _, a := range c.req.Operation {
			if (a.Name == "document-name" || a.Name == "document-format") && len(a.Values) > 0 {
				attrs[a.Name] = attrText(a)
			}
		}
	}
	if pj.format != "" {
		attrs["document-format"] = pj.format
	}

	j, err := s.jobs.Ingest(context.WithoutCancel(c.r.Context()), job.IngestRequest{
		PrinterSlug:    pj.slug,
		Protocol:       c.scheme,
		ClientAddr:     c.client,
		DeclaredFormat: pj.format,
		Attributes:     attrs,
		Body:           body,
		Fault:          pj.fault,
		Number:         pj.number,
	})
	if resp := s.ingestOutcome(c, j, err, ds, pj.fault); resp != nil {
		return resp
	}
	resp := c.newResponse(goipp.StatusOk, "")
	resp.Job = filterJobAttrs(s.jobAttributes(c, j), []string{"job-id", "job-uri", "job-state", "job-state-reasons"})
	return resp
}

// cancelMyJobs annule les travaux retenus et les travaux créés de l'utilisateur
// demandeur (tous si requesting-user-name est absent ou vide).
func (s *Server) cancelMyJobs(c *call) *goipp.Message {
	user := firstValue(c.req.Operation, "requesting-user-name")
	mine := func(attrs map[string]string) bool {
		return user == "" || attrs["requesting-user-name"] == user
	}

	held, _, err := s.jobs.List(c.r.Context(), job.Filter{Printer: c.p.Slug, Status: job.StatusHeld})
	if err != nil {
		s.logger.Error("lecture des travaux retenus impossible", "slug", c.p.Slug, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	canceled := 0
	for _, j := range held {
		if !mine(j.Attributes) {
			continue
		}
		switch err := s.jobs.Cancel(c.r.Context(), j.ID); {
		case err == nil:
			canceled++
		case errors.Is(err, job.ErrNotCancelable):
			// Libéré entre-temps : plus annulable, ignoré.
		default:
			s.logger.Error("annulation du travail impossible", "numéro", j.Number, "err", err)
			return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
		}
	}
	for _, j := range s.pendingJobs(c.p.Slug) {
		if mine(j.Attributes) && s.cancelPending(c.p.Slug, j.Number) {
			canceled++
		}
	}
	s.logger.Info("travaux IPP annulés (Cancel-My-Jobs)",
		slog.String("slug", c.p.Slug),
		slog.String("utilisateur", user),
		slog.Int("nombre", canceled),
		slog.String("client", c.client))
	return c.newResponse(goipp.StatusOk, "")
}
