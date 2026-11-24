package raw

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"time"

	"github.com/printpit/printpit/internal/detect"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

const (
	// decisionSize : taille du préfixe mémorisé avant de décider si la connexion
	// est un travail ou de simples requêtes d'état (évite de prendre une requête
	// coupée en deux lectures pour un travail).
	readChunk = 32 << 10
)

// Seuils variables (abaissés par les tests).
var (
	decisionSize = 8 << 10
	// maxStatusBuffer borne le tampon quand il ne contient que des requêtes d'état.
	maxStatusBuffer = 1 << 20
)

var (
	// Requêtes ZPL seules ; espaces et fins de ligne entre requêtes ne sont pas des données d'impression.
	zplOnlyQueries = regexp.MustCompile(`^(?:[ \t\r\n]*~H[SIQ][A-Z]{0,2})+[ \t\r\n]*$`)
	// ESC/POS : LF est une commande d'avance papier, aucun octet étranger n'est toléré.
	escposOnlyQueries = regexp.MustCompile(`(?s)^(?:\x10\x04.|\x1d\x61.)+$`)
)

// strictlyStatusQueries : data n'est faite que de requêtes d'état complètes
// (au moins une), sans octet pouvant être une donnée d'impression.
func strictlyStatusQueries(data []byte, kind printer.Kind) bool {
	switch kind {
	case printer.KindLabel:
		return zplOnlyQueries.Match(data)
	case printer.KindReceipt:
		return escposOnlyQueries.Match(data)
	}
	return false
}

// resetConn ferme la connexion par un RST (SetLinger(0)).
func resetConn(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
}

// ingestRun représente un Ingest en cours alimenté par un io.Pipe.
type ingestRun struct {
	pw   *io.PipeWriter
	done chan struct{}
	job  job.Job
	err  error
}

// handle traite une connexion : pannes, lecture, réponses d'état puis capture.
//
// Le corps est transmis en flux à Ingest (io.Pipe) pour que la limite de taille
// soit appliquée par le service de travaux. Ingest est démarré paresseusement :
// seuls les 8 Kio de tête sont gardés en mémoire pour décider si la connexion
// ne contient que des requêtes d'état (auquel cas aucun travail n'est créé).
func (m *Manager) handle(slug string, conn net.Conn) {
	p, ok := m.printers.Get(slug)
	if !ok {
		return
	}

	if f := p.Fault; f != nil {
		switch {
		case f.Type == printer.FaultOffline:
			if f.Once {
				m.printers.ConsumeFault(slug)
			}
			resetConn(conn)
			return
		case f.Type == printer.FaultSlow:
			// Retard seulement : la panne « once » n'est consommée qu'à la
			// création d'un vrai travail (start), pas par une connexion d'état seule.
			select {
			case <-time.After(time.Duration(f.DelayMS) * time.Millisecond):
			case <-m.ctx.Done():
			}
		}
	}

	var (
		st      ConnState
		pending []byte
		run     *ingestRun
		cut     error // coupure du flux (RST…) : travail enregistré rejeté
		buf     = make([]byte, readChunk)
	)
	start := func() {
		run = m.startIngest(slug, conn, m.consumeFault(slug))
		_, _ = run.pw.Write(pending)
		pending = nil
	}

	for {
		// À l'arrêt, l'échéance est ramenée à celle posée par shutdown.
		_ = conn.SetReadDeadline(m.readDeadline())
		n, err := conn.Read(buf)
		if interrupted(err) {
			cut = err
		}
		if n > 0 {
			chunk := buf[:n]
			// État courant : une panne posée en cours de connexion doit se refléter.
			if cur, found := m.printers.Get(slug); found {
				p = cur
			}
			if m.responder != nil {
				if resp := m.responder.Respond(p, &st, chunk); len(resp) > 0 {
					_ = conn.SetWriteDeadline(time.Now().Add(m.idle))
					if _, werr := conn.Write(resp); werr != nil {
						err = werr
					}
				}
			}
			switch {
			case run != nil:
				if _, werr := run.pw.Write(chunk); werr != nil {
					// Ingest s'est arrêté (erreur) : inutile de lire davantage.
					err = werr
				}
			default:
				pending = append(pending, chunk...)
				// Requêtes d'état complètes seules (sondage d'un WMS sur une
				// connexion persistante) : on les écarte au lieu de laisser le
				// préfixe grossir jusqu'à devenir un faux travail. Une requête
				// coupée en fin de tampon est conservée pour la suite.
				if keep := partialQueryTail(p.Kind, pending); len(pending) > keep {
					body := pending[:len(pending)-keep]
					if strictlyStatusQueries(body, p.Kind) {
						pending = append([]byte(nil), pending[len(pending)-keep:]...)
					}
				}
				if len(pending) >= decisionSize &&
					(len(pending) >= maxStatusBuffer || !detect.OnlyStatusQueries(pending, p.Kind)) {
					start()
				}
			}
		}
		if err != nil {
			break
		}
	}

	if run == nil {
		if detect.OnlyStatusQueries(pending, p.Kind) {
			m.counter(slug).Add(1)
			return
		}
		start()
	}
	if cut != nil {
		// Les octets reçus sont conservés ; Ingest enregistre le travail rejeté
		// (« Flux interrompu après N octets »).
		run.pw.CloseWithError(cut)
	} else {
		run.pw.Close()
	}
	<-run.done
	m.report(slug, run)
}

// interrupted indique une vraie coupure de lecture. La fin normale d'un travail
// Raw est la fermeture par le client (EOF) ou le délai d'inactivité (échéance,
// y compris celle de l'arrêt du serveur) : elles ne sont pas des coupures.
func interrupted(err error) bool {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, os.ErrDeadlineExceeded) {
		return false
	}
	var ne net.Error
	return !errors.As(err, &ne) || !ne.Timeout()
}

// consumeFault retourne la panne à appliquer au travail qui démarre (consommée
// si « once »). http-500 est sans objet en Raw : ni effet ni consommation.
func (m *Manager) consumeFault(slug string) *printer.Fault {
	if cur, ok := m.printers.Get(slug); ok && cur.Fault != nil && cur.Fault.Type == printer.FaultHTTP500 {
		return nil
	}
	return m.printers.ConsumeFault(slug)
}

// startIngest lance Ingest dans une goroutine, alimenté par un pipe.
func (m *Manager) startIngest(slug string, conn net.Conn, fault *printer.Fault) *ingestRun {
	pr, pw := io.Pipe()
	run := &ingestRun{pw: pw, done: make(chan struct{})}
	addr := conn.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	go func() {
		defer close(run.done)
		// Contexte détaché : les octets reçus doivent être conservés même à l'arrêt.
		run.job, run.err = m.jobs.Ingest(context.WithoutCancel(m.ctx), job.IngestRequest{
			PrinterSlug: slug,
			Protocol:    "raw",
			ClientAddr:  addr,
			Body:        pr,
			Fault:       fault,
		})
		// Débloque l'écrivain si Ingest s'arrête avant la fin du flux.
		_ = pr.CloseWithError(io.ErrClosedPipe)
	}()
	return run
}

// report journalise le résultat d'une capture ; un travail avec ID est capturé
// même si une étape suivante a échoué.
func (m *Manager) report(slug string, run *ingestRun) {
	switch {
	case run.err != nil && run.job.ID != "":
		m.logger.Error("travail Raw capturé mais suivi en échec", "slug", slug, "job", run.job.ID, "err", run.err)
	case run.err != nil:
		m.logger.Error("capture Raw en échec", "slug", slug, "err", run.err)
	}
}
