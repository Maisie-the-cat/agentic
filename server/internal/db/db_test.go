package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSeedCategoriesOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM categories`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("seeded categories = %d, err=%v", n, err)
	}
	if _, err := conn.Exec(`DELETE FROM categories`); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	conn, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.QueryRow(`SELECT COUNT(*) FROM categories`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("categories resurrected after delete-all: %d, err=%v", n, err)
	}
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("user_version = %d, err=%v", version, err)
	}
}

func TestOpenPathWithSpecialChars(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a?b#c%d e")
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := os.Stat(filepath.Join(dir, "agentic.db")); err != nil {
		t.Fatalf("database not created in intended directory: %v", err)
	}
	var mode string
	if err := conn.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, err=%v", mode, err)
	}
	var fk int
	if err := conn.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d, err=%v", fk, err)
	}
	info, err := os.Stat(filepath.Join(dir, "agentic.db"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("db permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestDuplicateActiveLoansRepairedOnOpen(t *testing.T) {
	dir := t.TempDir()
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a pre-index database with duplicate active loans.
	if _, err := conn.Exec(`DROP INDEX idx_loans_one_active`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO items(title,created_at,updated_at) VALUES('Dune','x','x')`); err != nil {
		t.Fatal(err)
	}
	for _, borrower := range []string{"First", "Second"} {
		if _, err := conn.Exec(`INSERT INTO loans(item_id,borrower,loaned_at) VALUES(1,?,'2026-01-01T00:00:00Z')`, borrower); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a pre-index (schema version 1) database: repair runs
	// as part of migration, not on every open of a current database.
	if _, err := conn.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	conn, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var active int
	var borrower string
	if err := conn.QueryRow(`SELECT COUNT(*) FROM loans WHERE returned_at IS NULL`).Scan(&active); err != nil || active != 1 {
		t.Fatalf("active loans after repair = %d, err=%v", active, err)
	}
	if err := conn.QueryRow(`SELECT borrower FROM loans WHERE returned_at IS NULL`).Scan(&borrower); err != nil || borrower != "Second" {
		t.Fatalf("kept loan = %q, err=%v; want newest", borrower, err)
	}
	// The unique index now rejects a second active loan.
	if _, err := conn.Exec(`INSERT INTO loans(item_id,borrower,loaned_at) VALUES(1,'Third','2026-01-02T00:00:00Z')`); err == nil {
		t.Fatal("second active loan insert should fail")
	}
}
