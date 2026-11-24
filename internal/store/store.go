// Package store persiste les imprimantes et les travaux (SQLite) ainsi que les blobs bruts (fichiers).
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/printpit/printpit/internal/printer"
	_ "modernc.org/sqlite" // pilote SQLite en Go pur (sans CGO)
)

// ErrNotFound est l'erreur « introuvable » (alias de printer.ErrNotFound, même valeur).
var ErrNotFound = printer.ErrNotFound

// idRe borne les identifiants de travaux : ils servent de nom de répertoire.
var idRe = regexp.MustCompile(`^[0-9A-Za-z]{1,64}$`)

// Store regroupe la base SQLite et le répertoire des blobs.
type Store struct {
	db  *sql.DB
	dir string

	// fsMu sérialise la publication d'une page d'aperçu (Mkdir render + Rename)
	// et la suppression du dossier d'un travail : sans lui, une page écrite
	// pendant un RemoveAll recrée render/ et fait échouer la suppression.
	fsMu sync.Mutex
}

// migrations : l'index i correspond à la version i+1 du schéma.
var migrations = []string{
	`CREATE TABLE printers (
		slug TEXT PRIMARY KEY,
		data TEXT NOT NULL
	);
	CREATE TABLE jobs (
		id TEXT PRIMARY KEY,
		printer TEXT NOT NULL,
		status TEXT NOT NULL,
		language TEXT NOT NULL,
		received_at INTEGER NOT NULL,
		data TEXT NOT NULL
	);
	CREATE INDEX jobs_received_at ON jobs (received_at);
	CREATE INDEX jobs_printer_received_at ON jobs (printer, received_at);`,
	// Migration 2 : numéro de travail ; les lignes existantes reçoivent leur rowid.
	`ALTER TABLE jobs ADD COLUMN number INTEGER;
	UPDATE jobs SET number = rowid;
	CREATE UNIQUE INDEX jobs_number ON jobs (number);`,
}

// Open ouvre (ou crée) dataDir/printpit.db et dataDir/jobs/, puis applique les migrations.
func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "jobs"), 0o755); err != nil {
		return nil, fmt.Errorf("création du répertoire de données : %w", err)
	}
	dsn := "file:" + filepath.Join(dataDir, "printpit.db") +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("ouverture de la base : %w", err)
	}
	// Une seule connexion : sérialise les écritures et évite les SQLITE_BUSY internes.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dir: dataDir}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	s.cleanRenderTemp()
	return s, nil
}

// Close ferme la base.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("table schema_version : %w", err)
	}
	var current int
	err := s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.db.Exec(`INSERT INTO schema_version (version) VALUES (0)`); err != nil {
			return fmt.Errorf("initialisation de schema_version : %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("lecture de schema_version : %w", err)
	}
	for v := current; v < len(migrations); v++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[v]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d : %w", v+1, err)
		}
		if _, err := tx.Exec(`UPDATE schema_version SET version = ?`, v+1); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
