// Package db opens the SQLite database and applies migrations.
package db

import (
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations.sql
var migrations string

const TokenHashKey = "api_token_hash"

var defaultCategories = []struct{ name, icon, color string }{
	{"Books", "book", "#4e79a7"},
	{"DVDs", "disc", "#f28e2b"},
	{"Games", "gamepad", "#59a14f"},
	{"Music", "music", "#e15759"},
	{"Other", "box", "#bab0ac"},
}

// Open creates the data directory, opens agentic.db inside it with WAL
// and foreign keys enabled, migrates, and seeds default categories.
func Open(dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "photos"), 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "agentic.db")
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite: one writer at a time; a single connection avoids
	// "database is locked" under concurrent requests.
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(migrations); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM categories`).Scan(&n); err != nil {
		conn.Close()
		return nil, err
	}
	if n == 0 {
		now := time.Now().UTC().Format(time.RFC3339)
		for _, c := range defaultCategories {
			if _, err := conn.Exec(`INSERT INTO categories(name,icon,color,created_at) VALUES(?,?,?,?)`,
				c.name, c.icon, c.color, now); err != nil {
				conn.Close()
				return nil, fmt.Errorf("seed categories: %w", err)
			}
		}
	}
	return conn, nil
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
