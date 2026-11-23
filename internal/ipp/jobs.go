package ipp

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/store"
)

// États de travail IPP (job-state).
const (
	jobStatePending     = 3
	jobStatePendingHeld = 4
	jobStateCanceled    = 7
	jobStateAborted     = 8
	jobStateCompleted   = 9
)

// Attributs de la requête conservés dans Job.Attributes (groupes opération et
// travail). Tout attribut listé dans job-creation-attributes-supported y figure :
// l'émulateur montre ce que le client a demandé, sans contrôle des valeurs.
var keptAttributes = []string{
	"job-name",
	"requesting-user-name",
	"document-format",
	"document-name",
	"copies",
	"media",
	"sides",
	"print-color-mode",
	"print-quality",
	"orientation-requested",
	"media-col",
	"output-bin",
	"finishings",
	"page-ranges",
	"print-content-optimize",
	"print-rendering-intent",
	"overrides",
}

// attrText donne la forme texte d'un attribut (valeurs séparées par des virgules).
func attrText(a goipp.Attribute) string {
	parts := make([]string, 0, len(a.Values))
	for _, v := range a.Values {
		parts = append(parts, v.V.String())
	}
	return strings.Join(parts, ",")
}

// requestAttributes extrait les attributs conservés ; job-name prend par
// défaut document-name, sinon « Sans titre ».
func requestAttributes(req *goipp.Message) map[string]string {
	out := map[string]string{}
	for _, group := range []goipp.Attributes{req.Operation, req.Job} {
		for _, a := range group {
			for _, name := range keptAttributes {
				if a.Name == name && len(a.Values) > 0 {
					out[name] = attrText(a)
				}
			}
		}
	}
	if out["job-name"] == "" {
		out["job-name"] = out["document-name"]
	}
	if out["job-name"] == "" {
		out["job-name"] = "Sans titre"
	}
	return out
}

// checkCompression valide l'attribut compression (none ou gzip).
func checkCompression(req *goipp.Message) (string, goipp.Status, bool) {
	switch v := firstValue(req.Operation, "compression"); v {
	case "", "none":
		return "", goipp.StatusOk, true
	case "gzip":
		return v, goipp.StatusOk, true
	default:
		return v, goipp.StatusErrorCompressionNotSupported, false
	}
}

func (s *Server) validateJob(c *call) *goipp.Message {
	if _, st, ok := checkCompression(c.req); !ok {
		return c.newResponse(st, "compression non prise en charge")
	}
	return c.newResponse(goipp.StatusOk, "")
}

func (s *Server) printJob(c *call) *goipp.Message {
	comp, st, ok := checkCompression(c.req)
	if !ok {
		return c.newResponse(st, "compression non prise en charge")
	}
	// Panne consommée ici seulement (une panne « once » vise ce travail).
	f := s.printers.ConsumeFault(c.p.Slug)
	if f != nil && !s.applyTransportFault(c, f) {
		return c.newResponse(goipp.StatusErrorInternal, "")
	}

	ds := newDocStream(c.body, comp)
	defer ds.Close()

	declared := firstValue(c.req.Operation, "document-format")
	// Contexte détaché : les octets reçus sont conservés même si le client part.
	j, err := s.jobs.Ingest(context.WithoutCancel(c.r.Context()), job.IngestRequest{
		PrinterSlug:    c.p.Slug,
		Protocol:       c.scheme,
		ClientAddr:     c.client,
		DeclaredFormat: declared,
		Attributes:     requestAttributes(c.req),
		Body:           ds.r,
		Fault:          f,
	})
	if resp := s.ingestOutcome(c, j, err, ds, f); resp != nil {
		return resp
	}
	resp := c.newResponse(goipp.StatusOk, "")
	resp.Job = filterJobAttrs(s.jobAttributes(c, j), []string{"job-id", "job-uri", "job-state", "job-state-reasons"})
	return resp
}

// docStream enveloppe le corps HTTP d'un document, avec décompression gzip
// éventuelle. L'erreur de lecture du corps HTTP est mémorisée pour savoir
// quelle couche a échoué : corps HTTP (coupure, troncature) ou gzip.
type docStream struct {
	http *errRecorder
	r    io.Reader
	gz   *lazyGzip
}

func newDocStream(body io.Reader, compression string) *docStream {
	ds := &docStream{http: &errRecorder{r: body}}
	ds.r = ds.http
	if compression == "gzip" {
		ds.gz = &lazyGzip{src: ds.http}
		ds.r = ds.gz
	}
	return ds
}

func (d *docStream) Close() {
	if d.gz != nil {
		_ = d.gz.Close()
	}
}

// ingestOutcome traduit le résultat de Ingest en réponse d'erreur ; renvoie nil
// quand le travail est accepté (l'appelant construit alors la réponse de succès).
// ds peut être nil (aucun flux de document dans la requête).
func (s *Server) ingestOutcome(c *call, j job.Job, err error, ds *docStream, f *printer.Fault) *goipp.Message {
	if errors.Is(err, job.ErrIncomplete) && j.ID != "" {
		s.logger.Warn("travail IPP incomplet, enregistré rejeté",
			"slug", c.p.Slug,
			"numéro", j.Number,
			"taille", j.Size,
			"client", c.client,
			"err", err)
		if ds != nil && ds.http.err == nil {
			// Le corps HTTP est complet : c'est la décompression qui a échoué.
			return c.newResponse(goipp.StatusErrorCompressionError, j.Reason)
		}
		return c.newResponse(goipp.StatusErrorBadRequest, j.Reason)
	}
	if err != nil {
		s.logger.Error("enregistrement du travail IPP impossible", "slug", c.p.Slug, "client", c.client, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	s.logger.Info("travail IPP reçu",
		"slug", c.p.Slug,
		"numéro", j.Number,
		"statut", j.Status,
		"langage", j.Language,
		"taille", j.Size,
		"protocole", c.scheme,
		"client", c.client)

	if j.Status == job.StatusRejected {
		if j.Truncated {
			return c.newResponse(goipp.StatusErrorRequestEntity, j.Reason)
		}
		return c.newResponse(s.rejectStatus(f), j.Reason)
	}
	return nil
}

// errRecorder mémorise la première erreur de lecture (hors io.EOF).
type errRecorder struct {
	r   io.Reader
	err error
}

func (e *errRecorder) Read(p []byte) (int, error) {
	if e.err != nil {
		// Erreur persistante : une relecture (finish après un io.Copy
		// interrompu) ne doit pas masquer la coupure par un io.EOF.
		return 0, e.err
	}
	n, err := e.r.Read(p)
	if err != nil && err != io.EOF && e.err == nil {
		e.err = err
	}
	return n, err
}

// lazyGzip décompresse à la première lecture : une erreur d'en-tête passe
// alors par Ingest comme toute erreur de flux (travail enregistré rejeté).
type lazyGzip struct {
	src io.Reader
	zr  *gzip.Reader
}

func (l *lazyGzip) Read(p []byte) (int, error) {
	if l.zr == nil {
		zr, err := gzip.NewReader(l.src)
		if err != nil {
			if err == io.EOF {
				// Corps vide : un flux gzip sans en-tête est tronqué, pas terminé.
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		l.zr = zr
	}
	return l.zr.Read(p)
}

func (l *lazyGzip) Close() error {
	if l.zr == nil {
		return nil
	}
	return l.zr.Close()
}

// rejectStatus traduit le IPPStatus d'une panne reject ; absent ou inconnu → server-error-busy.
func (s *Server) rejectStatus(f *printer.Fault) goipp.Status {
	if f == nil || f.IPPStatus == "" {
		return goipp.StatusErrorBusy
	}
	if st, ok := StatusByName(f.IPPStatus); ok {
		return st
	}
	s.logger.Warn("statut IPP de panne inconnu, server-error-busy utilisé", "ippStatus", f.IPPStatus)
	return goipp.StatusErrorBusy
}

// jobState traduit le statut d'un travail en job-state et job-state-reasons.
// Un travail rejeté (visible dans Get-Jobs) est rapporté « aborted ».
func jobState(st job.Status) (int, string) {
	switch st {
	case statusCreated:
		return jobStatePending, "none"
	case job.StatusHeld:
		return jobStatePendingHeld, "job-hold-until-specified"
	case job.StatusCanceled:
		return jobStateCanceled, "job-canceled-by-user"
	case job.StatusRejected:
		return jobStateAborted, "aborted-by-system"
	default:
		return jobStateCompleted, "job-completed-successfully"
	}
}

// jobAttributes construit tous les attributs de description d'un travail.
func (s *Server) jobAttributes(c *call, j job.Job) goipp.Attributes {
	state, reason := jobState(j.Status)
	name := j.Attributes["job-name"]
	if name == "" {
		name = "Sans titre"
	}
	user := j.Attributes["requesting-user-name"]
	if user == "" {
		user = "anonymous"
	}
	timeAttr := func(n string, t *time.Time) goipp.Attribute {
		if t == nil {
			return goipp.MakeAttribute(n, goipp.TagNoValue, goipp.Void{})
		}
		return goipp.MakeAttribute(n, goipp.TagInteger, goipp.Integer(s.upTime(*t)))
	}
	created := j.ReceivedAt
	// Le traitement est immédiat, sauf pour un travail retenu ou créé (jamais traité).
	var processing *time.Time
	if j.Status != job.StatusHeld && j.Status != statusCreated {
		processing = &created
	}
	return goipp.Attributes{
		goipp.MakeAttribute("job-id", goipp.TagInteger, goipp.Integer(j.Number)),
		goipp.MakeAttribute("job-uri", goipp.TagURI, goipp.String(c.printerURI+"/"+strconv.FormatInt(j.Number, 10))),
		goipp.MakeAttribute("job-printer-uri", goipp.TagURI, goipp.String(c.printerURI)),
		goipp.MakeAttribute("job-state", goipp.TagEnum, goipp.Integer(state)),
		goipp.MakeAttribute("job-state-reasons", goipp.TagKeyword, goipp.String(reason)),
		goipp.MakeAttribute("job-name", goipp.TagName, goipp.String(name)),
		goipp.MakeAttribute("job-originating-user-name", goipp.TagName, goipp.String(user)),
		goipp.MakeAttribute("job-printer-up-time", goipp.TagInteger, goipp.Integer(max(s.upTime(time.Now()), 1))),
		timeAttr("time-at-creation", &created),
		timeAttr("time-at-processing", processing),
		timeAttr("time-at-completed", j.CompletedAt),
	}
}

// filterJobAttrs garde les attributs demandés ; « all », « job-description »
// et « job-template » sélectionnent tout.
func filterJobAttrs(attrs goipp.Attributes, requested []string) goipp.Attributes {
	want := map[string]bool{}
	for _, r := range requested {
		if r == "all" || r == "job-description" || r == "job-template" {
			return attrs
		}
		want[r] = true
	}
	var out goipp.Attributes
	for _, a := range attrs {
		if want[a.Name] {
			out = append(out, a)
		}
	}
	return out
}

// jobNumber extrait le numéro de travail visé par job-id (ou job-uri).
func jobNumber(c *call) (int64, *goipp.Message) {
	var n int64
	if v := firstValue(c.req.Operation, "job-id"); v != "" {
		n, _ = strconv.ParseInt(v, 10, 64)
	} else if u := firstValue(c.req.Operation, "job-uri"); u != "" {
		if i := strings.LastIndex(u, "/"); i >= 0 {
			n, _ = strconv.ParseInt(u[i+1:], 10, 64)
		}
	} else {
		return 0, c.newResponse(goipp.StatusErrorBadRequest, "job-id ou job-uri requis")
	}
	if n <= 0 {
		return 0, c.newResponse(goipp.StatusErrorNotFound, "travail inconnu")
	}
	return n, nil
}

// lookupJob retrouve le travail visé par job-id (ou job-uri) sur l'imprimante de la requête.
func (s *Server) lookupJob(c *call) (job.Job, *goipp.Message) {
	n, errResp := jobNumber(c)
	if errResp != nil {
		return job.Job{}, errResp
	}
	return s.lookupJobNumber(c, n)
}

func (s *Server) lookupJobNumber(c *call, n int64) (job.Job, *goipp.Message) {
	j, err := s.jobs.GetByNumber(c.r.Context(), n)
	if errors.Is(err, store.ErrNotFound) || (err == nil && j.PrinterSlug != c.p.Slug) {
		return job.Job{}, c.newResponse(goipp.StatusErrorNotFound, "travail inconnu")
	}
	if err != nil {
		s.logger.Error("lecture du travail impossible", "numéro", n, "err", err)
		return job.Job{}, c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	return j, nil
}

func (s *Server) getJobAttributes(c *call) *goipp.Message {
	n, errResp := jobNumber(c)
	if errResp != nil {
		return errResp
	}
	j, ok := s.pendingAsJob(c.p.Slug, n)
	if !ok {
		if j, errResp = s.lookupJobNumber(c, n); errResp != nil {
			return errResp
		}
	}
	requested := values(c.req.Operation, "requested-attributes")
	if len(requested) == 0 {
		requested = []string{"all"}
	}
	resp := c.newResponse(goipp.StatusOk, "")
	resp.Job = filterJobAttrs(s.jobAttributes(c, j), requested)
	return resp
}

// getJobs : which-jobs completed / not-completed (défaut), limit, my-jobs ignoré ;
// requested-attributes absent = job-id et job-uri (RFC 8011).
func (s *Server) getJobs(c *call) *goipp.Message {
	which := firstValue(c.req.Operation, "which-jobs")
	if which == "" {
		which = "not-completed"
	}
	if which != "completed" && which != "not-completed" {
		return c.newResponse(goipp.StatusErrorAttributesOrValues, "which-jobs non pris en charge")
	}
	limit := 0
	if v := firstValue(c.req.Operation, "limit"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	requested := values(c.req.Operation, "requested-attributes")
	if len(requested) == 0 {
		requested = []string{"job-id", "job-uri"}
	}
	list, _, err := s.jobs.List(c.r.Context(), job.Filter{Printer: c.p.Slug})
	if err != nil {
		s.logger.Error("liste des travaux impossible", "slug", c.p.Slug, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	if which == "not-completed" {
		// Les travaux créés et non encore reçus complets sont en attente.
		list = append(list, s.pendingJobs(c.p.Slug)...)
	}
	var sel []job.Job
	for _, j := range list {
		if (j.Status == job.StatusHeld || j.Status == statusCreated) == (which == "not-completed") {
			sel = append(sel, j)
		}
	}
	// RFC 8011 : not-completed du plus ancien au plus récent, completed du
	// plus récent au plus ancien (le numéro croît avec l'ordre de création).
	sort.SliceStable(sel, func(a, b int) bool {
		if which == "completed" {
			return sel[a].Number > sel[b].Number
		}
		return sel[a].Number < sel[b].Number
	})
	if limit > 0 && len(sel) > limit {
		sel = sel[:limit]
	}
	resp := c.newResponse(goipp.StatusOk, "")
	groups := goipp.Groups{{Tag: goipp.TagOperationGroup, Attrs: resp.Operation}}
	for _, j := range sel {
		groups = append(groups, goipp.Group{Tag: goipp.TagJobGroup, Attrs: filterJobAttrs(s.jobAttributes(c, j), requested)})
	}
	return goipp.NewMessageWithGroups(resp.Version, resp.Code, resp.RequestID, groups)
}

func (s *Server) cancelJob(c *call) *goipp.Message {
	n, errResp := jobNumber(c)
	if errResp != nil {
		return errResp
	}
	if s.cancelPending(c.p.Slug, n) {
		s.logger.Info("travail IPP créé annulé", "slug", c.p.Slug, "numéro", n, "client", c.client)
		return c.newResponse(goipp.StatusOk, "")
	}
	j, errResp := s.lookupJobNumber(c, n)
	if errResp != nil {
		return errResp
	}
	err := s.jobs.Cancel(c.r.Context(), j.ID)
	switch {
	case errors.Is(err, job.ErrNotCancelable):
		return c.newResponse(goipp.StatusErrorNotPossible, "seul un travail retenu peut être annulé")
	case err != nil:
		s.logger.Error("annulation du travail impossible", "numéro", j.Number, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	s.logger.Info("travail IPP annulé", "slug", c.p.Slug, "numéro", j.Number, "client", c.client)
	return c.newResponse(goipp.StatusOk, "")
}
