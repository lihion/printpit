// Package lpd implémente un serveur LPD (RFC 1179) qui capture les travaux
// reçus dans le service de travaux, comme le font les serveurs Raw et IPP.
package lpd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

const (
	ack = 0x00
	nak = 0x01

	// maxControlSize borne la taille d'un fichier de contrôle (quelques lignes en pratique).
	maxControlSize = 1 << 20
	// shutdownGrace laisse un instant aux connexions en cours avant l'arrêt.
	shutdownGrace = time.Second
)

// Server est le serveur LPD : une file par imprimante dont LPD est activé
// (nom de file = slug).
type Server struct {
	printers *printer.Service
	jobs     *job.Service
	dataDir  string
	maxSize  int64         // taille maximale d'un travail (0 = illimitée)
	idle     time.Duration // délai d'inactivité d'une connexion (0 = aucun)
	logger   *slog.Logger

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	stopAt atomic.Int64 // échéance d'arrêt (UnixNano), 0 = serveur en marche
}

// errBadTrailer : l'octet qui suit un fichier n'est pas nul (abandon du client, RFC 1179).
var errBadTrailer = errors.New("octet terminateur non nul")

// NewServer crée le serveur. maxSize et idle reprennent la configuration du
// serveur Raw (PRINTPIT_MAX_JOB_SIZE, PRINTPIT_RAW_IDLE_TIMEOUT).
func NewServer(printers *printer.Service, jobs *job.Service, dataDir string, maxSize int64, idle time.Duration, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		printers: printers,
		jobs:     jobs,
		dataDir:  dataDir,
		maxSize:  maxSize,
		idle:     idle,
		logger:   logger,
		conns:    map[net.Conn]struct{}{},
	}
	if dataDir != "" {
		s.removeOrphanTempFiles()
	}
	return s
}

// tmpDir est le dossier des fichiers de données en cours de réception.
func (s *Server) tmpDir() string { return filepath.Join(s.dataDir, "tmp") }

// removeOrphanTempFiles supprime les fichiers temporaires LPD d'un processus
// précédent. Appelée par NewServer, avant toute connexion : aucun fichier
// vivant n'existe encore.
func (s *Server) removeOrphanTempFiles() {
	stale, err := filepath.Glob(filepath.Join(s.tmpDir(), "lpd-*"))
	if err != nil {
		return
	}
	for _, p := range stale {
		if err := os.Remove(p); err == nil {
			s.logger.Info("fichier temporaire LPD orphelin supprimé", "chemin", p)
		}
	}
}

// Serve accepte les connexions jusqu'à l'annulation de ctx, puis ferme le
// listener et attend la fin des connexions en cours.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	var wg sync.WaitGroup
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-stopped:
			return
		}
		_ = ln.Close()
		s.mu.Lock()
		stop := time.Now().Add(shutdownGrace)
		s.stopAt.Store(stop.UnixNano())
		for c := range s.conns {
			_ = c.SetReadDeadline(stop)
		}
		s.mu.Unlock()
	}()
	defer func() {
		close(stopped)
		wg.Wait()
	}()

	backoff := 5 * time.Millisecond
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}
			s.logger.Warn("accept LPD en échec, nouvel essai", "err", err, "delai", backoff)
			time.Sleep(backoff)
			backoff = min(backoff*2, time.Second)
			continue
		}
		backoff = 5 * time.Millisecond
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		if at := s.stopAt.Load(); at != 0 {
			_ = conn.SetReadDeadline(time.Unix(0, at))
		}
		s.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, conn)
				s.mu.Unlock()
				_ = conn.Close()
			}()
			s.handle(ctx, conn)
		}()
	}
}

// idleReader pose une échéance d'inactivité avant chaque lecture, plafonnée
// par l'échéance d'arrêt du serveur lorsqu'il s'arrête.
type idleReader struct {
	conn net.Conn
	srv  *Server
}

func (r idleReader) Read(p []byte) (int, error) {
	var deadline time.Time
	if r.srv.idle > 0 {
		deadline = time.Now().Add(r.srv.idle)
	}
	if at := r.srv.stopAt.Load(); at != 0 {
		if stop := time.Unix(0, at); deadline.IsZero() || stop.Before(deadline) {
			deadline = stop
		}
	}
	if !deadline.IsZero() {
		_ = r.conn.SetReadDeadline(deadline)
	}
	return r.conn.Read(p)
}

// drain termine proprement après un refus : fin d'écriture (le NAK part avant
// la fermeture) puis lecture bornée des octets encore envoyés par le client,
// pour éviter qu'un RST n'efface le NAK.
func (c *session) drain() {
	if tc, ok := c.conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, _ = io.Copy(io.Discard, io.LimitReader(c.conn, 16<<20))
}

// resetConn ferme la connexion par un RST (SetLinger(0)).
func resetConn(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
}

// session est l'état d'une connexion en mode « réception de travail ».
type session struct {
	s     *Server
	conn  net.Conn
	r     *bufio.Reader
	p     printer.Printer
	fault *printer.Fault // panne consommée à l'ouverture du travail
	addr  string

	control *controlFile // fichier de contrôle reçu, en attente de données
	pending []*dataFile  // fichiers de données reçus, en attente du contrôle
}

// controlFile : attributs communs du travail et noms de document par fichier de données.
type controlFile struct {
	attrs map[string]string
	names map[string]string // nom du fichier de données (dfA…) -> ligne N associée
}

type dataFile struct {
	path    string
	name    string // nom annoncé par le client (dfA…)
	number  int64
	size    int64
	readErr error // coupure du flux pendant la réception (nil = fichier complet)
}

// errReader termine un corps partiel par l'erreur de lecture d'origine, pour
// qu'Ingest enregistre le travail rejeté (job.ErrIncomplete) avec les octets reçus.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	r := bufio.NewReader(idleReader{conn: conn, srv: s})
	line, err := r.ReadSlice('\n')
	if err != nil || len(line) < 2 {
		return
	}
	cmd := line[0]
	fields := strings.Fields(string(line[1 : len(line)-1]))
	if len(fields) == 0 {
		_, _ = conn.Write([]byte{nak})
		return
	}
	queue := fields[0]
	p, ok := s.printers.Get(queue)
	if !ok || !p.LPD.Enabled {
		_, _ = conn.Write([]byte{nak})
		return
	}
	if f := p.Fault; f != nil && f.Type == printer.FaultOffline {
		if f.Once {
			s.printers.ConsumeFault(queue)
		}
		resetConn(conn)
		return
	}

	addr := conn.RemoteAddr().String()
	if host, _, e := net.SplitHostPort(addr); e == nil {
		addr = host
	}

	switch cmd {
	case 0x01: // impression des travaux en attente : rien à faire
		_, _ = conn.Write([]byte{ack})
	case 0x02:
		sess := &session{s: s, conn: conn, r: r, p: p, addr: addr}
		sess.receiveJob(ctx)
	case 0x03, 0x04:
		s.queueState(ctx, conn, p, cmd == 0x04)
	case 0x05: // suppression : acquittée sans effet
		_, _ = conn.Write([]byte{ack})
	default:
		_, _ = conn.Write([]byte{nak})
	}
}

// queueState répond à une demande d'état de file (court ou long).
func (s *Server) queueState(ctx context.Context, conn net.Conn, p printer.Printer, long bool) {
	var b strings.Builder
	if p.Fault != nil && p.Fault.Type == printer.FaultOffline {
		fmt.Fprintf(&b, "%s is offline\n", p.Name)
	} else {
		fmt.Fprintf(&b, "%s is ready and printing\n", p.Name)
	}
	held, _, err := s.jobs.List(ctx, job.Filter{Printer: p.Slug, Status: job.StatusHeld})
	if err != nil {
		s.logger.Error("lecture des travaux retenus impossible", "slug", p.Slug, "err", err)
	}
	for _, j := range held {
		user := j.Attributes["requesting-user-name"]
		if long {
			fmt.Fprintf(&b, "held %d %s %d bytes %s\n", j.Number, user, j.Size, j.Reason)
		} else {
			fmt.Fprintf(&b, "held %d %s\n", j.Number, user)
		}
	}
	_ = conn.SetWriteDeadline(time.Now().Add(max(s.idle, time.Second)))
	_, _ = io.WriteString(conn, b.String())
}

// reply envoie un octet d'acquittement.
func (c *session) reply(b byte) bool {
	if c.s.idle > 0 {
		_ = c.conn.SetWriteDeadline(time.Now().Add(c.s.idle))
	}
	_, err := c.conn.Write([]byte{b})
	return err == nil
}

// receiveJob traite la sous-négociation d'un travail (commande 0x02).
func (c *session) receiveJob(ctx context.Context) {
	defer c.cleanup(ctx)

	// Panne consommée à l'ouverture du travail ; http-500 est sans objet en LPD.
	if cur, ok := c.s.printers.Get(c.p.Slug); ok && cur.Fault != nil && cur.Fault.Type != printer.FaultHTTP500 {
		c.fault = c.s.printers.ConsumeFault(c.p.Slug)
	}
	if f := c.fault; f != nil && f.Type == printer.FaultSlow {
		select {
		case <-time.After(time.Duration(f.DelayMS) * time.Millisecond):
		case <-ctx.Done():
		}
	}
	if !c.reply(ack) {
		return
	}

	for {
		sub, err := c.r.ReadByte()
		if err != nil {
			return // fin de connexion normale, ou travail abandonné (cleanup journalise)
		}
		line, err := c.r.ReadSlice('\n')
		if err != nil {
			return
		}
		if sub == 0x01 { // abandon du travail
			c.discardPending("travail abandonné par le client")
			if !c.reply(ack) {
				return
			}
			continue
		}
		if sub != 0x02 && sub != 0x03 {
			c.reply(nak)
			return
		}
		parts := strings.Fields(string(line))
		if len(parts) < 1 {
			c.reply(nak)
			return
		}
		name := ""
		if len(parts) > 1 {
			name = parts[1]
		}
		size, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || size < 0 {
			c.reply(nak)
			return
		}
		limit := c.s.maxSize
		if sub == 0x02 {
			limit = maxControlSize
		}
		if limit > 0 && size > limit {
			c.s.logger.Warn("fichier LPD annoncé trop volumineux, refusé",
				"slug", c.p.Slug, "taille", size, "maximum", limit, "client", c.addr)
			c.reply(nak)
			c.drain()
			return
		}
		if !c.reply(ack) {
			return
		}
		var ok bool
		if sub == 0x02 {
			ok = c.receiveControl(ctx, size)
		} else {
			ok = c.receiveData(ctx, size, name)
		}
		if !ok {
			return
		}
	}
}

// readTrailer lit l'octet qui suit un fichier de taille annoncée : 0 attendu,
// une autre valeur est un abandon du client (errBadTrailer).
func (c *session) readTrailer() error {
	b, err := c.r.ReadByte()
	if err != nil {
		return err
	}
	if b != 0 {
		return errBadTrailer
	}
	return nil
}

// receiveControl lit le fichier de contrôle puis ingère les données en attente.
func (c *session) receiveControl(ctx context.Context, size int64) bool {
	var data []byte
	var err error
	if size == 0 {
		data, err = io.ReadAll(io.LimitReader(c.r, maxControlSize+1))
		if len(data) > maxControlSize {
			c.reply(nak)
			return false
		}
	} else {
		data = make([]byte, size)
		if _, err = io.ReadFull(c.r, data); err == nil {
			err = c.readTrailer()
		}
	}
	if errors.Is(err, errBadTrailer) {
		c.s.logger.Warn("fichier de contrôle LPD abandonné par le client (terminateur non nul)", "slug", c.p.Slug, "client", c.addr)
		c.reply(nak)
		return false
	}
	if err != nil {
		c.s.logger.Warn("déconnexion pendant le fichier de contrôle LPD", "slug", c.p.Slug, "client", c.addr, "err", err)
		return false
	}
	c.control = parseControl(string(data))
	if len(c.pending) == 0 {
		return c.reply(ack)
	}
	return c.reply(c.flush(ctx))
}

// receiveData reçoit un fichier de données dans <DATA>/tmp/lpd-<numéro>, puis
// l'ingère si le fichier de contrôle est déjà arrivé.
func (c *session) receiveData(ctx context.Context, size int64, name string) bool {
	number, err := c.s.jobs.ReserveNumber(ctx)
	if err != nil {
		c.s.logger.Error("réservation du numéro de travail impossible", "slug", c.p.Slug, "err", err)
		c.reply(nak)
		return false
	}
	dir := c.s.tmpDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		c.s.logger.Error("création du dossier temporaire LPD impossible", "chemin", dir, "err", err)
		c.reply(nak)
		return false
	}
	path := filepath.Join(dir, "lpd-"+strconv.FormatInt(number, 10))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		c.s.logger.Error("création du fichier temporaire LPD impossible", "chemin", path, "err", err)
		c.reply(nak)
		return false
	}

	var got int64
	overflow := false
	if size > 0 {
		got, err = io.CopyN(f, c.r, size)
		if err == io.EOF {
			err = io.ErrUnexpectedEOF // fichier plus court que la taille annoncée
		}
		if err == nil {
			if terr := c.readTrailer(); errors.Is(terr, errBadTrailer) {
				err = terr
			} else if terr != nil {
				// Toutes les données annoncées sont arrivées : seul le terminateur manque.
				c.s.logger.Warn("terminateur LPD manquant après un fichier de données complet",
					"slug", c.p.Slug, "client", c.addr, "err", terr)
			}
		}
	} else {
		// Taille 0 : flux jusqu'à la fermeture. Un octet de plus que le maximum
		// suffit à détecter le dépassement (signalé, jamais tronqué en silence).
		var src io.Reader = c.r
		if c.s.maxSize > 0 {
			src = io.LimitReader(c.r, c.s.maxSize+1)
		}
		got, err = io.Copy(f, src)
		overflow = c.s.maxSize > 0 && got > c.s.maxSize
	}
	if cerr := f.Close(); cerr != nil {
		// Erreur disque : rien de fiable à ingérer.
		_ = os.Remove(path)
		c.s.logger.Error("écriture du fichier temporaire LPD impossible", "chemin", path, "err", cerr)
		c.reply(nak)
		return false
	}
	if errors.Is(err, errBadTrailer) {
		// Abandon volontaire du client (RFC 1179) : rien n'est ingéré.
		_ = os.Remove(path)
		c.s.logger.Warn("fichier de données LPD abandonné par le client (terminateur non nul), rien n'est ingéré",
			"slug", c.p.Slug, "client", c.addr, "reçus", got)
		c.reply(nak)
		return false
	}
	if err != nil {
		// Coupure, délai d'inactivité ou arrêt du serveur : les octets reçus sont
		// ingérés, travail rejeté (attributs du contrôle s'il est déjà arrivé).
		c.s.logger.Warn("déconnexion pendant le fichier de données LPD, partiel enregistré rejeté",
			"slug", c.p.Slug, "client", c.addr, "reçus", got, "attendus", size, "err", err)
		c.pending = append(c.pending, &dataFile{path: path, name: name, number: number, size: got, readErr: err})
		c.flush(ctx)
		return false
	}
	df := &dataFile{path: path, name: name, number: number, size: got}
	if overflow {
		// Dépassement : le travail est enregistré rejeté et tronqué par Ingest.
		c.pending = append(c.pending, df)
		c.reply(c.flush(ctx))
		c.drain()
		return false
	}
	c.pending = append(c.pending, df)
	if c.control == nil {
		return c.reply(ack) // données avant le contrôle : ingestion à l'arrivée du contrôle
	}
	ok := c.flush(ctx)
	if size == 0 {
		// Flux terminé par la fermeture : la réponse peut ne plus partir, sans conséquence.
		c.reply(ok)
		return false
	}
	return c.reply(ok)
}

// flush ingère les fichiers de données en attente ; retourne l'octet de réponse.
func (c *session) flush(ctx context.Context) byte {
	reply := byte(ack)
	for _, df := range c.pending {
		if !c.ingest(ctx, df) {
			reply = nak
		}
	}
	c.pending = nil
	return reply
}

// ingest transmet un fichier de données à Ingest et supprime le fichier temporaire.
// Retourne faux si le client doit recevoir un refus.
func (c *session) ingest(ctx context.Context, df *dataFile) bool {
	defer os.Remove(df.path)
	f, err := os.Open(df.path)
	if err != nil {
		c.s.logger.Error("lecture du fichier temporaire LPD impossible", "chemin", df.path, "err", err)
		return false
	}
	defer f.Close()

	var body io.Reader = f
	if df.readErr != nil {
		body = io.MultiReader(f, errReader{df.readErr})
	}
	attrs := map[string]string{}
	if c.control != nil {
		for k, v := range c.control.attrs {
			attrs[k] = v
		}
		delete(attrs, "document-name")
		if n := c.control.names[df.name]; n != "" {
			attrs["document-name"] = n
		}
	}
	if attrs["document-name"] == "" && df.name != "" {
		attrs["document-name"] = df.name
	}
	j, err := c.s.jobs.Ingest(context.WithoutCancel(ctx), job.IngestRequest{
		PrinterSlug: c.p.Slug,
		Protocol:    "lpd",
		ClientAddr:  c.addr,
		Attributes:  attrs,
		Body:        body,
		Fault:       c.fault,
		Number:      df.number,
	})
	switch {
	case errors.Is(err, job.ErrIncomplete):
		c.s.logger.Error("travail LPD interrompu, enregistré rejeté", "slug", c.p.Slug, "job", j.ID, "err", err)
		return false
	case err != nil && j.ID != "":
		c.s.logger.Error("travail LPD capturé mais suivi en échec", "slug", c.p.Slug, "job", j.ID, "err", err)
		return false
	case err != nil:
		c.s.logger.Error("capture LPD en échec", "slug", c.p.Slug, "err", err)
		return false
	}
	return j.Status != job.StatusRejected
}

// discardPending supprime les données en attente et journalise la raison.
func (c *session) discardPending(reason string) {
	for _, df := range c.pending {
		c.s.logger.Warn("fichier de données LPD abandonné, rien n'est ingéré",
			"slug", c.p.Slug, "client", c.addr, "taille", df.size, "raison", reason)
		_ = os.Remove(df.path)
	}
	c.pending = nil
	c.control = nil
}

// cleanup termine la connexion : les fichiers de données reçus complets mais
// sans fichier de contrôle sont ingérés avec des attributs minimaux (aucune
// perte silencieuse) ; la réponse ne peut plus partir, seul le journal en témoigne.
func (c *session) cleanup(ctx context.Context) {
	if len(c.pending) > 0 {
		c.s.logger.Warn("connexion LPD terminée sans fichier de contrôle, données ingérées avec attributs minimaux",
			"slug", c.p.Slug, "client", c.addr, "fichiers", len(c.pending))
		c.control = nil
		c.flush(ctx)
	}
	c.discardPending("connexion terminée avant un travail complet")
}

// parseControl extrait les attributs d'un fichier de contrôle (RFC 1179 §6).
// Une ligne N se rattache au fichier de données de la ligne de format voisine
// (qui la suit ou la précède).
func parseControl(text string) *controlFile {
	attrs := map[string]string{}
	names := map[string]string{}
	var current, pendingN string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 2 {
			continue
		}
		val := line[1:]
		switch line[0] {
		case 'J':
			attrs["job-name"] = val
		case 'P':
			attrs["requesting-user-name"] = val
		case 'H':
			attrs["host"] = val
		case 'N':
			if _, set := attrs["document-name"]; !set {
				attrs["document-name"] = val
			}
			if current != "" && names[current] == "" {
				names[current] = val
			} else {
				pendingN = val
			}
		case 'l', 'o', 'f', 'p', 'r', 'c', 't', 'd', 'g', 'v', 'n', 'k':
			if _, set := attrs["lpd-format"]; !set {
				attrs["lpd-format"] = string(line[0])
			}
			current = val
			if pendingN != "" {
				names[current] = pendingN
				pendingN = ""
			}
		}
	}
	return &controlFile{attrs: attrs, names: names}
}
