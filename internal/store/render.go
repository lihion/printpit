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

// WritePage écrit l'aperçu PNG de la page n (à partir de 1) dans
// jobs/<id>/render/<n>.png, atomiquement : fichier temporaire puis rename, une
// page lue n'est donc jamais partielle. Le répertoire du travail n'est jamais
// créé : un travail supprimé pendant son rendu donne ErrNotFound.
func (s *Store) WritePage(id string, n int, r io.Reader) (err error) {
	if n < 1 {
		return fmt.Errorf("numéro de page invalide %d", n)
	}
	dir, err := s.renderDir(id)
	if err != nil {
		return err
	}
	// Mkdir et non MkdirAll : échoue si le dossier du travail a disparu.
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("travail %q : %w", id, ErrNotFound)
		}
		return err
	}
	f, err := os.CreateTemp(dir, ".page-*.tmp")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("travail %q : %w", id, ErrNotFound)
		}
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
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
	return os.Rename(f.Name(), filepath.Join(dir, strconv.Itoa(n)+".png"))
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
