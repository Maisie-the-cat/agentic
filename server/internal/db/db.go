// Package db opens the SQLite database and applies migrations.
package db

import (
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations.sql
var migrations string

const TokenHashKey = "api_token_hash"

// SchemaVersion is stored in PRAGMA user_version. Migrations are
// idempotent CREATE ... IF NOT EXISTS statements for now; the version
// lets a future release add stepwise migrations and lets us refuse to
// open a database written by a newer release.
const SchemaVersion = 1

const seededKey = "seeded_default_categories"

var defaultCategories = []struct{ name, icon, color string }{
	{"Books", "book", "#4e79a7"},
	{"DVDs", "disc", "#f28e2b"},
	{"Games", "gamepad", "#59a14f"},
	{"Music", "music", "#e15759"},
	{"Other", "box", "#bab0ac"},
}

// DSN builds a SQLite URI for path. The path is URL-escaped so data
// directories containing '?', '#', '%' or spaces open the intended
// file with the intended pragmas. Exported for restore validation.
func DSN(path string, readOnly bool) string {
	q := url.Values{}
	q.Set("_txlock", "immediate")
	pragmas := []string{
		"foreign_keys(1)", "busy_timeout(5000)",
		"cache_size(-16000)", "temp_store(MEMORY)", "mmap_size(67108864)",
	}
	if !readOnly {
		// journal_mode/synchronous would write to a read-only file.
		pragmas = append(pragmas, "journal_mode(WAL)", "synchronous(NORMAL)")
	}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	if readOnly {
		q.Set("mode", "ro")
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()
}

// Open creates the data directory, opens agentic.db inside it with WAL
// and foreign keys enabled, migrates, and seeds default categories on
// first run only.
func Open(dataDir string) (*sql.DB, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("data directory must not be empty")
	}
	_, statErr := os.Stat(dataDir)
	freshDir := os.IsNotExist(statErr)
	if err := os.MkdirAll(filepath.Join(dataDir, "photos"), 0o700); err != nil {
		return nil, err
	}
	if freshDir {
		// MkdirAll's mode is subject to umask; tighten the directory
		// we just created (it holds the token hash and inventory).
		_ = os.Chmod(dataDir, 0o700)
	}
	path := filepath.Join(dataDir, "agentic.db")
	conn, err := sql.Open("sqlite", DSN(path, false))
	if err != nil {
		return nil, err
	}
	// WAL allows concurrent readers; _txlock=immediate makes write
	// transactions take the write lock up front, so a small pool is
	// safe and readers are not blocked behind one another.
	conn.SetMaxOpenConns(4)
	conn.SetMaxIdleConns(4)
	conn.SetConnMaxIdleTime(5 * time.Minute)
	if err := migrate(conn); err != nil {
		conn.Close()
		return nil, err
	}
	// The database holds the API token hash; keep it owner-only even
	// if it was created under a permissive umask.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Chmod(path+suffix, 0o600)
	}
	return conn, nil
}

func migrate(conn *sql.DB) error {
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > SchemaVersion {
		return fmt.Errorf("database schema version %d is newer than this binary supports (%d); upgrade agentic", version, SchemaVersion)
	}
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(migrations); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := seedCategories(tx); err != nil {
		return err
	}
	// PRAGMA does not accept bound parameters, so the version is set
	// with a literal statement selected by switch — never by formatting
	// a value into SQL text. Add a case when SchemaVersion increases.
	var setVersion string
	switch SchemaVersion {
	case 1:
		setVersion = `PRAGMA user_version = 1`
	default:
		return fmt.Errorf("no literal PRAGMA statement for schema version %d", SchemaVersion)
	}
	if _, err := tx.Exec(setVersion); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return tx.Commit()
}

// seedCategories inserts the default categories exactly once. The
// settings flag means deleting every category does not resurrect them
// on the next start; databases from before the flag existed are
// recognised by having data (or a token) and are not re-seeded.
func seedCategories(tx *sql.Tx) error {
	var seeded string
	err := tx.QueryRow(`SELECT value FROM settings WHERE key=?`, seededKey).Scan(&seeded)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if seeded != "" {
		return nil
	}
	var categories, items, tokens int
	if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM categories),
		(SELECT COUNT(*) FROM items),
		(SELECT COUNT(*) FROM settings WHERE key=?)`, TokenHashKey).
		Scan(&categories, &items, &tokens); err != nil {
		return err
	}
	if categories == 0 && items == 0 && tokens == 0 {
		now := time.Now().UTC().Format(time.RFC3339)
		for _, c := range defaultCategories {
			if _, err := tx.Exec(`INSERT INTO categories(name,icon,color,created_at) VALUES(?,?,?,?)`,
				c.name, c.icon, c.color, now); err != nil {
				return fmt.Errorf("seed categories: %w", err)
			}
		}
	}
	_, err = tx.Exec(`INSERT INTO settings(key,value) VALUES(?, '1')
		ON CONFLICT(key) DO UPDATE SET value='1'`, seededKey)
	return err
}

// GetSetting returns "" if unset.
func GetSetting(conn *sql.DB, key string) (string, error) {
	var v string
	err := conn.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func SetSetting(conn *sql.DB, key, value string) error {
	_, err := conn.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
