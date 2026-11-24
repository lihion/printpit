package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/printpit/printpit/internal/job"
)

// renderDir renvoie jobs/<id>/render, répertoire des aperçus PNG du travail.
func (s *Store) renderDir(id string) (string, error) {
	dir, err := s.jobDir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "render"), nil
}

// ErrDiscarded signale une page écartée par WritePageIf (rendu fermé ou abandonné).
var ErrDiscarded = errors.New("page d'aperçu écartée")

// renderTempPrefix préfixe les temporaires de pages dans <data>/tmp (partagé
// avec IPP et LPD, qui utilisent leurs propres préfixes).
const renderTempPrefix = "render-"

// ghostTempPrefix préfixe les dossiers de travail de Ghostscript/GhostPCL
// (internal/render/ghost) dans <data>/tmp.
const ghostTempPrefix = "ghost-"

func (s *Store) tmpDir() string { return filepath.Join(s.dir, "tmp") }

// cleanRenderTemp supprime les temporaires de pages laissés par un arrêt brutal.
func (s *Store) cleanRenderTemp() {
	stale, _ := filepath.Glob(filepath.Join(s.tmpDir(), renderTempPrefix+"*"))
	for _, p := range stale {
		_ = os.Remove(p)
	}
	dirs, _ := filepath.Glob(filepath.Join(s.tmpDir(), ghostTempPrefix+"*"))
	for _, p := range dirs {
		_ = os.RemoveAll(p)
	}
}

// removeJobDir supprime le dossier d'un travail sous fsMu (cf. Store.fsMu).
func (s *Store) removeJobDir(dir string) error {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	return os.RemoveAll(dir)
}

// WritePage écrit l'aperçu PNG de la page n (à partir de 1) dans
// jobs/<id>/render/<n>.png, atomiquement : le flux est copié dans un
// temporaire de <data>/tmp, puis publié par rename. Le dossier du travail
// n'est jamais créé : un travail supprimé donne ErrNotFound.
func (s *Store) WritePage(id string, n int, r io.Reader) error {
	return s.WritePageIf(id, n, r, nil)
}

// WritePageIf est WritePage avec une condition revérifiée au moment de la
// publication (sous le verrou des suppressions) : keep() faux écarte la page
// (ErrDiscarded). keep nil = toujours publier.
func (s *Store) WritePageIf(id string, n int, r io.Reader, keep func() bool) (err error) {
	if n < 1 {
		return fmt.Errorf("numéro de page invalide %d", n)
	}
	jobDir, err := s.jobDir(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.tmpDir(), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.tmpDir(), renderTempPrefix+"*.png")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o644); err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	// Publication sous fsMu : le travail existe encore et aucune suppression
	// n'est en cours.
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	if keep != nil && !keep() {
		return ErrDiscarded
	}
	if _, err := os.Stat(jobDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("travail %q : %w", id, ErrNotFound)
		}
		return err
	}
	dir := filepath.Join(jobDir, "render")
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, strconv.Itoa(n)+".png"))
}

// OpenPage ouvre l'aperçu PNG de la page n, ou renvoie ErrNotFound.
func (s *Store) OpenPage(id string, n int) (io.ReadCloser, error) {
	dir, err := s.renderDir(id)
	if err != nil {
		return nil, err
	}
	if n < 1 {
		return nil, fmt.Errorf("page %d du travail %q : %w", n, id, ErrNotFound)
	}
	f, err := os.Open(filepath.Join(dir, strconv.Itoa(n)+".png"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("page %d du travail %q : %w", n, id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// RemoveRender supprime tous les aperçus du travail (le brut reste) ; idempotent.
func (s *Store) RemoveRender(id string) error {
	dir, err := s.renderDir(id)
	if err != nil {
		return err
	}
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	return os.RemoveAll(dir)
}

// SetRenderResult enregistre atomiquement l'issue d'un rendu sans toucher aux
// autres champs : renderStatus, renderError et pages (seulement si le travail
// n'a pas encore de compte de pages et pages > 0). Renvoie le travail à jour,
// ou ErrNotFound s'il a été supprimé.
func (s *Store) SetRenderResult(ctx context.Context, id, status, renderErr string, pages int) (job.Job, error) {
	var (
		data string
		num  sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx,
		`UPDATE jobs SET data = json_set(data,
			'$.renderStatus', ?1,
			'$.renderError', ?2,
			'$.pages', CASE
				WHEN COALESCE(json_extract(data, '$.pages'), 0) = 0 AND ?3 > 0 THEN ?3
				ELSE COALESCE(json_extract(data, '$.pages'), 0)
			END)
		WHERE id = ?4
		RETURNING data, number`,
		status, renderErr, pages, id).Scan(&data, &num)
	if errors.Is(err, sql.ErrNoRows) {
		return job.Job{}, fmt.Errorf("travail %q : %w", id, ErrNotFound)
	}
	if err != nil {
		return job.Job{}, err
	}
	return scanJob(data, num)
}
