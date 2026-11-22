package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/printpit/printpit/internal/printer"
)

// SavePrinter insère ou remplace l'imprimante (upsert par slug).
func (s *Store) SavePrinter(ctx context.Context, p printer.Printer) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO printers (slug, data) VALUES (?, ?)
		 ON CONFLICT(slug) DO UPDATE SET data = excluded.data`, p.Slug, string(data))
	return err
}

// GetPrinter renvoie l'imprimante ou ErrNotFound.
func (s *Store) GetPrinter(ctx context.Context, slug string) (printer.Printer, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM printers WHERE slug = ?`, slug).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return printer.Printer{}, fmt.Errorf("imprimante %q : %w", slug, ErrNotFound)
	}
	if err != nil {
		return printer.Printer{}, err
	}
	var p printer.Printer
	if err := json.Unmarshal([]byte(data), &p); err != nil {
		return printer.Printer{}, err
	}
	return p, nil
}

// ListPrinters renvoie toutes les imprimantes, triées par slug.
func (s *Store) ListPrinters(ctx context.Context) ([]printer.Printer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM printers ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []printer.Printer
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var p printer.Printer
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePrinter supprime l'imprimante (ses travaux sont conservés) ou renvoie ErrNotFound.
func (s *Store) DeletePrinter(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM printers WHERE slug = ?`, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("imprimante %q : %w", slug, ErrNotFound)
	}
	return nil
}
