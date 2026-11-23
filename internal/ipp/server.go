package ipp

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/webui"
)

// JobService regroupe les opérations de job.Service utilisées par le serveur IPP.
type JobService interface {
	Ingest(ctx context.Context, req job.IngestRequest) (job.Job, error)
	Get(ctx context.Context, id string) (job.Job, error)
	GetByNumber(ctx context.Context, n int64) (job.Job, error)
	List(ctx context.Context, f job.Filter) ([]job.Job, int, error)
	Cancel(ctx context.Context, id string) error
	ReserveNumber(ctx context.Context) (int64, error)
}

// Server répond aux requêtes IPP adressées aux imprimantes virtuelles.
type Server struct {
	printers  *printer.Service
	jobs      JobService
	dataDir   string
	maxSize   int64
	hostname  string
	adminPort int
	logger    *slog.Logger
	start     time.Time

	pmu        sync.Mutex // protège pending (et pendingJob.last)
	pending    map[int64]*pendingJob
	pendingTTL time.Duration
}

// NewServer crée le serveur IPP. maxJobSize borne les octets cumulés des
// documents d'un travail créé (0 = pas de borne) ; les fichiers temporaires
// orphelins d'un processus précédent sont supprimés ici (aucun travail en
// attente n'existe encore). hostname sert d'hôte des URI quand la requête
// n'a pas d'en-tête Host ; adminPort est le port de l'IHM (printer-more-info).
func NewServer(printers *printer.Service, jobs JobService, dataDir string, maxJobSize int64, hostname string, adminPort int, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		printers:   printers,
		jobs:       jobs,
		dataDir:    dataDir,
		maxSize:    maxJobSize,
		hostname:   hostname,
		adminPort:  adminPort,
		logger:     logger,
		start:      time.Now(),
		pending:    map[int64]*pendingJob{},
		pendingTTL: defaultPendingTTL,
	}
	if dataDir != "" {
		s.removeOrphanTempFiles()
	}
	return s
}

// Handler sert /ipp/print/{slug} : POST application/ipp uniquement.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ipp/print/{slug}", s.serveHTTP)
	return mux
}

// upTime donne la valeur printer-up-time à l'instant t (secondes depuis la
// création du serveur, 1 au démarrage ; négative pour un instant antérieur).
func (s *Server) upTime(t time.Time) int {
	return int(t.Sub(s.start)/time.Second) + 1
}

// abortKind décrit une réponse remplacée par une panne de transport.
type abortKind int

const (
	abortNone    abortKind = iota
	abortDrop              // connexion fermée sans réponse (offline)
	abortHTTP500           // HTTP 500 sans corps IPP
)

// call porte le contexte d'une requête IPP en cours de traitement.
type call struct {
	r          *http.Request
	req        *goipp.Message
	body       *bufio.Reader // suite du corps HTTP : données du document
	p          printer.Printer
	scheme     string   // "ipp" ou "ipps"
	printerURI string   // URI de l'imprimante dans le schéma de la requête
	uris       []string // ipp puis ipps
	host       string   // hôte des URI (sans port)
	client     string   // IP du client
	abort      abortKind
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "méthode non autorisée : POST application/ipp attendu", http.StatusMethodNotAllowed)
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/ipp" {
		http.Error(w, "Content-Type application/ipp attendu", http.StatusBadRequest)
		return
	}
	// Le décodeur goipp lit exactement le message IPP ; le reste du flux
	// (le document) est ensuite transmis tel quel, sans mise en mémoire complète.
	// L'en-tête IPP est décodé sous plafond (goipp n'en borne pas la taille),
	// plafond levé ensuite pour le document.
	hl := &headerLimiter{r: r.Body, left: maxHeaderSize}
	body := bufio.NewReaderSize(hl, 32<<10)
	var req goipp.Message
	err := req.Decode(body)
	hl.lift()
	if err != nil && hl.exceeded {
		s.logger.Warn("requête IPP refusée : attributs trop volumineux",
			"client", r.RemoteAddr, "maximum", maxHeaderSize)
		tooLarge(w, hl.prefix)
		return
	}
	if err != nil {
		s.logger.Debug("requête IPP illisible", "client", r.RemoteAddr, "err", err)
		http.Error(w, "message IPP invalide", http.StatusBadRequest)
		return
	}

	c := s.newCall(r, &req, body)
	resp := s.dispatch(c)
	s.logger.Debug("opération IPP",
		"op", goipp.Op(req.Code).String(),
		"imprimante", c.p.Slug,
		"slug", r.PathValue("slug"),
		"client", c.client,
		"statut", goipp.Status(resp.Code).String())

	switch c.abort {
	case abortDrop:
		dropConnection(w)
		return
	case abortHTTP500:
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	data, err := resp.EncodeBytes()
	if err != nil {
		s.logger.Error("encodage de la réponse IPP impossible", "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/ipp")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// maxHeaderSize plafonne l'en-tête IPP (attributs) d'une requête.
const maxHeaderSize = 1 << 20

// errHeaderTooLarge : l'en-tête IPP dépasse maxHeaderSize.
var errHeaderTooLarge = errors.New("en-tête IPP trop volumineux")

// headerLimiter plafonne les octets lus tant que l'en-tête IPP est décodé,
// et retient ses 8 premiers octets (version, code, request-id) pour pouvoir
// répondre en IPP. lift lève le plafond pour la suite (le document).
type headerLimiter struct {
	r        io.Reader
	left     int64
	lifted   bool
	exceeded bool
	prefix   []byte
}

func (h *headerLimiter) Read(p []byte) (int, error) {
	if !h.lifted {
		if h.left <= 0 {
			h.exceeded = true
			return 0, errHeaderTooLarge
		}
		if int64(len(p)) > h.left {
			p = p[:h.left]
		}
	}
	n, err := h.r.Read(p)
	if !h.lifted {
		h.left -= int64(n)
		if missing := 8 - len(h.prefix); missing > 0 {
			h.prefix = append(h.prefix, p[:min(n, missing)]...)
		}
	}
	return n, err
}

func (h *headerLimiter) lift() { h.lifted = true }

// tooLarge répond client-error-bad-request en IPP (version et request-id
// repris de la requête), ou HTTP 413 si l'en-tête n'a même pas 8 octets.
// La connexion est ensuite fermée : le reste du corps n'est pas lu.
func tooLarge(w http.ResponseWriter, prefix []byte) {
	w.Header().Set("Connection", "close")
	if len(prefix) < 8 {
		http.Error(w, "en-tête IPP trop volumineux", http.StatusRequestEntityTooLarge)
		return
	}
	version := responseVersion(goipp.Version(binary.BigEndian.Uint16(prefix[0:2])))
	id := binary.BigEndian.Uint32(prefix[4:8])
	resp := goipp.NewResponse(version, goipp.StatusErrorBadRequest, id)
	resp.Operation.Add(goipp.MakeAttribute("attributes-charset", goipp.TagCharset, goipp.String("utf-8")))
	resp.Operation.Add(goipp.MakeAttribute("attributes-natural-language", goipp.TagLanguage, goipp.String("fr")))
	resp.Operation.Add(goipp.MakeAttribute("status-message", goipp.TagText,
		goipp.String("attributs de la requête trop volumineux (maximum 1 Mio)")))
	data, err := resp.EncodeBytes()
	if err != nil {
		http.Error(w, "en-tête IPP trop volumineux", http.StatusRequestEntityTooLarge)
		return
	}
	w.Header().Set("Content-Type", "application/ipp")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// newCall calcule schéma, URI et adresse client de la requête.
func (s *Server) newCall(r *http.Request, req *goipp.Message, body *bufio.Reader) *call {
	c := &call{r: r, req: req, body: body, scheme: "ipp"}
	if r.TLS != nil {
		c.scheme = "ipps"
	}
	c.client = r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		c.client = h
	}
	host, port := s.hostPort(r)
	c.host = host
	slug := r.PathValue("slug")
	hp := net.JoinHostPort(host, port)
	c.uris = []string{
		"ipp://" + hp + "/ipp/print/" + slug,
		"ipps://" + hp + "/ipp/print/" + slug,
	}
	c.printerURI = c.scheme + "://" + hp + "/ipp/print/" + slug
	return c
}

// hostPort retourne l'hôte (en-tête Host sans port, sinon hostname) et le port
// des URI (port de l'en-tête Host, sinon port local de la connexion, sinon 631).
func (s *Server) hostPort(r *http.Request) (string, string) {
	host, port := r.Host, ""
	if h, p, err := net.SplitHostPort(r.Host); err == nil {
		host, port = h, p
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		host = s.hostname
	}
	if port == "" {
		if a, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
			port = strconv.Itoa(a.Port)
		} else {
			port = "631"
		}
	}
	return host, port
}

func (s *Server) adminURL(host string) string {
	return "http://" + net.JoinHostPort(host, strconv.Itoa(s.adminPort))
}

// responseVersion : 2.0 si la requête est en 2.0, sinon 1.1.
func responseVersion(v goipp.Version) goipp.Version {
	if v == goipp.MakeVersion(2, 0) {
		return v
	}
	return goipp.MakeVersion(1, 1)
}

// newResponse crée une réponse avec les attributs d'opération obligatoires ;
// msg (facultatif) est renvoyé dans status-message.
func (c *call) newResponse(status goipp.Status, msg string) *goipp.Message {
	m := goipp.NewResponse(responseVersion(c.req.Version), status, c.req.RequestID)
	lang := "fr"
	if l := firstValue(c.req.Operation, "attributes-natural-language"); l == "en" {
		lang = l
	}
	m.Operation.Add(goipp.MakeAttribute("attributes-charset", goipp.TagCharset, goipp.String("utf-8")))
	m.Operation.Add(goipp.MakeAttribute("attributes-natural-language", goipp.TagLanguage, goipp.String(lang)))
	if msg != "" {
		m.Operation.Add(goipp.MakeAttribute("status-message", goipp.TagText, goipp.String(msg)))
	}
	return m
}

// hasAttr indique si l'attribut est présent.
func hasAttr(attrs goipp.Attributes, name string) bool {
	for _, a := range attrs {
		if a.Name == name {
			return true
		}
	}
	return false
}

// firstValue renvoie la première valeur (forme texte) d'un attribut, ou "".
func firstValue(attrs goipp.Attributes, name string) string {
	for _, a := range attrs {
		if a.Name == name && len(a.Values) > 0 {
			return a.Values[0].V.String()
		}
	}
	return ""
}

// isSubmission indique les opérations qui consomment la panne (envoi de
// document ; Create-Job n'en fait pas partie, la panne est consommée à l'envoi).
func isSubmission(op goipp.Op) bool {
	return op == goipp.OpPrintJob || op == goipp.OpSendDocument || op == goipp.OpCloseJob
}

func (s *Server) dispatch(c *call) *goipp.Message {
	req := c.req
	if v := req.Version; v.Major() < 1 || v.Major() > 2 {
		return c.newResponse(goipp.StatusErrorVersionNotSupported, "version IPP non prise en charge")
	}
	op := req.Operation
	if len(op) < 2 || op[0].Name != "attributes-charset" || op[1].Name != "attributes-natural-language" {
		return c.newResponse(goipp.StatusErrorBadRequest, "attributes-charset et attributes-natural-language doivent ouvrir la requête")
	}
	// RFC 8011 § 4.1.1 : request-id doit être compris entre 1 et 2^31-1.
	if req.RequestID == 0 || req.RequestID > 1<<31-1 {
		return c.newResponse(goipp.StatusErrorBadRequest, "request-id invalide")
	}
	// RFC 8011 § 4.2 et 4.3 : la cible est désignée par printer-uri (ou job-uri
	// pour les opérations de travail).
	if !hasAttr(op, "printer-uri") && !hasAttr(op, "job-uri") {
		return c.newResponse(goipp.StatusErrorBadRequest, "attribut printer-uri manquant")
	}
	p, ok := s.printers.Get(c.r.PathValue("slug"))
	if !ok || !p.IPP.Enabled {
		return c.newResponse(goipp.StatusErrorNotFound, "imprimante inconnue")
	}
	c.p = p
	s.sweepPending()

	code := goipp.Op(req.Code)
	// Hors envoi de document, seules les pannes permanentes (non « once ») de
	// transport s'appliquent, sans être consommées : une panne « once » vise
	// le prochain travail, pas les interrogations qui le précèdent.
	if !isSubmission(code) && p.Fault != nil && !p.Fault.Once {
		if !s.applyTransportFault(c, p.Fault) {
			return c.newResponse(goipp.StatusErrorInternal, "")
		}
	}

	switch code {
	case goipp.OpPrintJob:
		return s.printJob(c)
	case goipp.OpCreateJob:
		return s.createJob(c)
	case goipp.OpSendDocument:
		return s.sendDocument(c)
	case goipp.OpCloseJob:
		return s.closeJob(c)
	case goipp.OpCancelMyJobs:
		return s.cancelMyJobs(c)
	case goipp.OpValidateJob:
		return s.validateJob(c)
	case goipp.OpGetPrinterAttributes:
		return s.getPrinterAttributes(c)
	case goipp.OpGetJobs:
		return s.getJobs(c)
	case goipp.OpGetJobAttributes:
		return s.getJobAttributes(c)
	case goipp.OpCancelJob:
		return s.cancelJob(c)
	case goipp.OpIdentifyPrinter:
		return s.identifyPrinter(c)
	default:
		return c.newResponse(goipp.StatusErrorOperationNotSupported, "opération non prise en charge")
	}
}

// applyTransportFault applique offline (connexion coupée), http-500 et slow
// (attente). Renvoie false si le traitement doit s'arrêter (c.abort est alors
// positionné, ou le client est parti pendant l'attente).
func (s *Server) applyTransportFault(c *call, f *printer.Fault) bool {
	switch f.Type {
	case printer.FaultOffline:
		c.abort = abortDrop
		return false
	case printer.FaultHTTP500:
		c.abort = abortHTTP500
		return false
	case printer.FaultSlow:
		t := time.NewTimer(time.Duration(f.DelayMS) * time.Millisecond)
		defer t.Stop()
		select {
		case <-t.C:
		case <-c.r.Context().Done():
			c.abort = abortDrop
			return false
		}
	}
	return true
}

// getPrinterAttributes : requested-attributes absent = « all » (choix de
// simplicité ; RFC 8011 accepte cette valeur par défaut côté imprimante).
func (s *Server) getPrinterAttributes(c *call) *goipp.Message {
	held, _, err := s.jobs.List(c.r.Context(), job.Filter{Printer: c.p.Slug, Status: job.StatusHeld})
	if err != nil {
		s.logger.Error("lecture des travaux retenus impossible", "slug", c.p.Slug, "err", err)
		return c.newResponse(goipp.StatusErrorInternal, "erreur interne")
	}
	now := time.Now()
	state, reasons := StateFromFault(c.p.Fault)
	info := PrinterInfo{
		Printer:      c.p,
		URIs:         c.uris,
		AdminURL:     s.adminURL(c.host),
		IconURL:      s.adminURL(c.host) + webui.IconPath,
		State:        state,
		StateReasons: reasons,
		JobsQueued:   len(held),
		UpTime:       max(s.upTime(now), 1),
		OpTimeout:    int(s.pendingTTL / time.Second),
		Now:          now,
	}
	resp := c.newResponse(goipp.StatusOk, "")
	resp.Printer = PrinterAttributes(info, values(c.req.Operation, "requested-attributes"))
	return resp
}

func (s *Server) identifyPrinter(c *call) *goipp.Message {
	actions := values(c.req.Operation, "identify-actions")
	s.logger.Info("identification de l'imprimante demandée", "slug", c.p.Slug, "actions", actions, "client", c.client)
	s.printers.Identify(c.p.Slug)
	return c.newResponse(goipp.StatusOk, "")
}

// values renvoie toutes les valeurs (forme texte) d'un attribut.
func values(attrs goipp.Attributes, name string) []string {
	var out []string
	for _, a := range attrs {
		if a.Name == name {
			for _, v := range a.Values {
				out = append(out, v.V.String())
			}
		}
	}
	return out
}

// dropConnection coupe la connexion sans réponse (RST via SO_LINGER 0).
func dropConnection(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		panic(http.ErrAbortHandler) // HTTP/2 : abandon du flux
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	raw := conn
	if tc, ok := raw.(*tls.Conn); ok {
		raw = tc.NetConn()
	}
	if lc, ok := raw.(interface{ SetLinger(int) error }); ok {
		_ = lc.SetLinger(0)
	}
	_ = raw.Close()
}
