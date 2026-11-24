package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/printpit/printpit/internal/job"
)

// jobDir valide l'identifiant (anti traversée de chemin) et renvoie le répertoire du travail.
func (s *Store) jobDir(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("identifiant de travail invalide %q", id)
	}
	return filepath.Join(s.dir, "jobs", id), nil
}

// WriteRaw écrit le flux dans jobs/<id>/raw, au plus max octets (max <= 0 : sans limite).
// Au-delà, le reste du flux est consommé et jeté, et truncated vaut true.
// Sur une erreur (lecture ou écriture), size compte les octets déjà écrits et
// le fichier partiel est conservé ; à l'appelant de le garder ou de le supprimer.
func (s *Store) WriteRaw(id string, r io.Reader, max int64) (size int64, truncated bool, err error) {
	dir, err := s.jobDir(id)
	if err != nil {
		return 0, false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, false, err
	}
	f, err := os.Create(filepath.Join(dir, "raw"))
	if err != nil {
		return 0, false, err
	}
	src := r
	if max > 0 {
		src = io.LimitReader(r, max)
	}
	size, err = io.Copy(f, src)
	if err != nil {
		_ = f.Close()
		return size, false, err
	}
	if max > 0 {
		extra, err := io.Copy(io.Discard, r)
		truncated = extra > 0
		if err != nil {
			_ = f.Close()
			return size, truncated, err
		}
	}
	if err := f.Close(); err != nil {
		return size, truncated, err
	}
	return size, truncated, nil
}

// OpenRaw ouvre le blob brut du travail, ou renvoie ErrNotFound.
func (s *Store) OpenRaw(id string) (io.ReadCloser, error) {
	dir, err := s.jobDir(id)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, "raw"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("blob du travail %q : %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// numberArg stocke NULL pour un numéro non attribué (0) : l'index unique tolère plusieurs NULL.
func numberArg(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// scanJob décode un travail depuis (data, number) ; la colonne fait foi pour le numéro.
func scanJob(data string, number sql.NullInt64) (job.Job, error) {
	var j job.Job
	if err := json.Unmarshal([]byte(data), &j); err != nil {
		return job.Job{}, err
	}
	j.Number = number.Int64
	if j.RenderStatus == "" {
		// Travail antérieur au rendu d'aperçu : pas de renderStatus en base.
		j.RenderStatus = job.RenderNone
	}
	return j, nil
}

// GetJobByNumber renvoie le travail portant ce numéro, ou ErrNotFound.
func (s *Store) GetJobByNumber(ctx context.Context, n int64) (job.Job, error) {
	var (
		data string
		num  sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT data, number FROM jobs WHERE number = ?`, n).Scan(&data, &num)
	if errors.Is(err, sql.ErrNoRows) {
		return job.Job{}, fmt.Errorf("travail n°%d : %w", n, ErrNotFound)
	}
	if err != nil {
		return job.Job{}, err
	}
	return scanJob(data, num)
}

// MaxNumber renvoie le plus grand numéro attribué (0 si aucun travail).
func (s *Store) MaxNumber(ctx context.Context) (int64, error) {
	var n sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(number) FROM jobs`).Scan(&n); err != nil {
		return 0, err
	}
	return n.Int64, nil
}

// InsertJob enregistre un nouveau travail ; l'identifiant est fourni par l'appelant.
func (s *Store) InsertJob(ctx context.Context, j job.Job) error {
	if !idRe.MatchString(j.ID) {
		return fmt.Errorf("identifiant de travail invalide %q", j.ID)
	}
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO jobs (id, number, printer, status, language, received_at, data) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		j.ID, numberArg(j.Number), j.PrinterSlug, string(j.Status), string(j.Language), j.ReceivedAt.UnixNano(), string(data))
	return err
}

// mergeData est l'expression SQL du nouveau JSON d'un travail (paramètre ?5)
// qui conserve le résultat du rendu déjà en base : renderStatus, renderError
// et pages (si le nouveau compte est nul). Ces champs n'appartiennent qu'à
// SetRenderResult ; une copie lue avant la fin du rendu (ReleaseHeld, Cancel)
// ne doit pas les écraser.
const mergeData = `json_set(?5,
	'$.renderStatus', COALESCE(json_extract(data, '$.renderStatus'), json_extract(?5, '$.renderStatus')),
	'$.renderError', COALESCE(json_extract(data, '$.renderError'), json_extract(?5, '$.renderError'), ''),
	'$.pages', CASE
		WHEN COALESCE(json_extract(?5, '$.pages'), 0) = 0 THEN COALESCE(json_extract(data, '$.pages'), 0)
		ELSE json_extract(?5, '$.pages')
	END)`

// UpdateJob remplace un travail existant, ou renvoie ErrNotFound. Le numéro
// n'est jamais modifié : NULL n'existe que pour les données de test, et un
// Number à 0 ne doit pas effacer un numéro attribué. Le résultat du rendu en
// base est conservé (cf. mergeData).
func (s *Store) UpdateJob(ctx context.Context, j job.Job) error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET printer = ?1, status = ?2, language = ?3, received_at = ?4, data = `+mergeData+` WHERE id = ?6`,
		j.PrinterSlug, string(j.Status), string(j.Language), j.ReceivedAt.UnixNano(), string(data), j.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("travail %q : %w", j.ID, ErrNotFound)
	}
	return nil
}

// UpdateJobIfStatus remplace un travail seulement s'il est encore au statut
// from (transition atomique) ; applied indique si la ligne a été modifiée. Le
// résultat du rendu en base est conservé (cf. mergeData).
func (s *Store) UpdateJobIfStatus(ctx context.Context, j job.Job, from job.Status) (applied bool, err error) {
	data, err := json.Marshal(j)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET printer = ?1, status = ?2, language = ?3, received_at = ?4, data = `+mergeData+` WHERE id = ?6 AND status = ?7`,
		j.PrinterSlug, string(j.Status), string(j.Language), j.ReceivedAt.UnixNano(), string(data), j.ID, string(from))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// RemoveRaw supprime le blob d'un travail (jobs/<id>) sans toucher à la base :
// nettoyage d'une réception dont l'enregistrement a échoué.
func (s *Store) RemoveRaw(id string) error {
	dir, err := s.jobDir(id)
	if err != nil {
		return err
	}
	return s.removeJobDir(dir)
}

// GetJob renvoie le travail ou ErrNotFound.
func (s *Store) GetJob(ctx context.Context, id string) (job.Job, error) {
	var (
		data string
		num  sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT data, number FROM jobs WHERE id = ?`, id).Scan(&data, &num)
	if errors.Is(err, sql.ErrNoRows) {
		return job.Job{}, fmt.Errorf("travail %q : %w", id, ErrNotFound)
	}
	if err != nil {
		return job.Job{}, err
	}
	return scanJob(data, num)
}

// ListJobs renvoie les travaux filtrés (plus récents d'abord) et le total sans Limit/Offset.
func (s *Store) ListJobs(ctx context.Context, f job.Filter) ([]job.Job, int, error) {
	var (
		conds []string
		args  []any
	)
	if f.Printer != "" {
		conds = append(conds, "printer = ?")
		args = append(args, f.Printer)
	}
	if f.Language != "" {
		conds = append(conds, "language = ?")
		args = append(args, f.Language)
	}
	if f.Protocol != "" {
		// Le protocole n'a pas de colonne dédiée : il vit dans le JSON du travail.
		conds = append(conds, "json_extract(data, '$.protocol') = ?")
		args = append(args, f.Protocol)
	}
	if f.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(f.Status))
	}
	if f.RenderStatus != "" {
		// Champ JSON absent (travail antérieur au rendu d'aperçu) = none.
		conds = append(conds, "COALESCE(json_extract(data, '$.renderStatus'), ?) = ?")
		args = append(args, job.RenderNone, f.RenderStatus)
	}
	if !f.Since.IsZero() {
		conds = append(conds, "received_at >= ?")
		args = append(args, f.Since.UnixNano())
	}
	if !f.Until.IsZero() {
		conds = append(conds, "received_at <= ?")
		args = append(args, f.Until.UnixNano())
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `SELECT data, number FROM jobs` + where + ` ORDER BY received_at DESC, id DESC`
	qargs := append([]any{}, args...)
	if f.Limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		qargs = append(qargs, f.Limit, max(f.Offset, 0))
	} else if f.Offset > 0 {
		query += ` LIMIT -1 OFFSET ?`
		qargs = append(qargs, f.Offset)
	}
	rows, err := s.db.QueryContext(ctx, query, qargs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []job.Job{}
	for rows.Next() {
		var (
			data string
			num  sql.NullInt64
		)
		if err := rows.Scan(&data, &num); err != nil {
			return nil, 0, err
		}
		j, err := scanJob(data, num)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, j)
	}
	return out, total, rows.Err()
}

// DeleteJob supprime le répertoire jobs/<id> puis la ligne ; ErrNotFound si la ligne n'existe pas.
// Le blob part en premier : en cas d'échec la ligne subsiste et une purge ultérieure réessaiera.
func (s *Store) DeleteJob(ctx context.Context, id string) error {
	dir, err := s.jobDir(id)
	if err != nil {
		return err
	}
	if err := s.removeJobDir(dir); err != nil {
		return fmt.Errorf("suppression du blob du travail %q : %w", id, err)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("travail %q : %w", id, ErrNotFound)
	}
	return nil
}

// DeleteAllJobs supprime toutes les lignes puis uniquement les blobs de ces
// travaux : le blob d'une réception en cours (écrit, pas encore inséré) est préservé.
func (s *Store) DeleteAllJobs(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `DELETE FROM jobs RETURNING id`)
	if err != nil {
		return err
	}
	var deleted []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		deleted = append(deleted, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range deleted {
		dir, err := s.jobDir(id)
		if err != nil {
			return err
		}
		if err := s.removeJobDir(dir); err != nil {
			return fmt.Errorf("suppression du blob du travail %q : %w", id, err)
		}
	}
	return nil
}

// Purge applique la rétention : au plus maxJobs travaux (les plus récents) et aucun plus vieux
// que maxAge à la date now. Une valeur à 0 désactive la limite. Renvoie le nombre supprimé.
func (s *Store) Purge(ctx context.Context, maxJobs int, maxAge time.Duration, now time.Time) (int, error) {
	doomed := map[string]struct{}{}
	collect := func(query string, args ...any) error {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			doomed[id] = struct{}{}
		}
		return rows.Err()
	}
	if maxJobs > 0 {
		if err := collect(`SELECT id FROM jobs ORDER BY received_at DESC, id DESC LIMIT -1 OFFSET ?`, maxJobs); err != nil {
			return 0, err
		}
	}
	if maxAge > 0 {
		if err := collect(`SELECT id FROM jobs WHERE received_at < ?`, now.Add(-maxAge).UnixNano()); err != nil {
			return 0, err
		}
	}
	ids := make([]string, 0, len(doomed))
	for id := range doomed {
		ids = append(ids, id)
	}
	return s.deleteJobs(ctx, ids)
}

// deleteJobs supprime chaque travail en continuant malgré les erreurs individuelles ;
// renvoie le nombre de suppressions effectives (un travail déjà disparu n'est pas compté)
// et les erreurs agrégées.
func (s *Store) deleteJobs(ctx context.Context, ids []string) (int, error) {
	n := 0
	var errs []error
	for _, id := range ids {
		switch err := s.DeleteJob(ctx, id); {
		case err == nil:
			n++
		case errors.Is(err, ErrNotFound):
		default:
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}
