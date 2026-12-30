package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func seedDataDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`INSERT INTO items(title,created_at,updated_at) VALUES('Dune','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "photos", "cover.jpg"), []byte("jpeg-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO photos(item_id,filename,mime,size,created_at)
		VALUES(1,'cover.jpg','image/jpeg',10,'2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBackupRestoreTarRoundtrip(t *testing.T) {
	src := seedDataDir(t)
	conn, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := backup(conn, src, archive); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if info, _ := os.Stat(archive); info.Mode().Perm() != 0o600 {
		t.Fatalf("backup permissions = %o, want 600", info.Mode().Perm())
	}

	dest := filepath.Join(t.TempDir(), "restored")
	if err := restore(dest, archive, false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "photos", "cover.jpg")); err != nil || string(data) != "jpeg-bytes" {
		t.Fatalf("restored photo: %q err=%v", data, err)
	}
	conn, err = db.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var title string
	if err := conn.QueryRow(`SELECT title FROM items`).Scan(&title); err != nil || title != "Dune" {
		t.Fatalf("restored item = %q err=%v", title, err)
	}
}

func TestRestoreRefusesAndForceKeepsAside(t *testing.T) {
	src := seedDataDir(t)
	conn, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.db")
	if err := backup(conn, src, archive); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if info, _ := os.Stat(archive); info.Mode().Perm() != 0o600 {
		t.Fatalf("db backup permissions = %o, want 600", info.Mode().Perm())
	}

	dest := seedDataDir(t) // already has a database
	if err := restore(dest, archive, false); err == nil {
		t.Fatal("restore over existing data without --force should fail")
	}
	if err := restore(dest, archive, true); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Dir(dest))
	aside := false
	for _, e := range entries {
		if strings.Contains(e.Name(), ".pre-restore-") {
			aside = true
		}
	}
	if !aside {
		t.Fatal("previous data directory was not kept aside")
	}
}

func TestRestoreRejectsTraversalAndGarbage(t *testing.T) {
	dir := t.TempDir()
	evil := filepath.Join(dir, "evil.tar.gz")
	f, err := os.Create(evil)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := []byte("pwned")
	if err := tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o600, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	tw.Write(body)
	tw.Close()
	gz.Close()
	f.Close()
	dest := filepath.Join(dir, "restored")
	if err := restore(dest, evil, false); err == nil {
		t.Fatal("tar with ../ entry should be rejected")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("traversal entry was written to disk")
	}

	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restore(dest, garbage, false); err == nil {
		t.Fatal("non-database backup should be rejected")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("failed restore should not create the data directory")
	}
}

func TestParseMDNSFlags(t *testing.T) {
	t.Setenv("AGENTIC_MDNS", "")
	t.Setenv("AGENTIC_MDNS_NAME", "")
	cfg, rest, err := parseFlags("serve", []string{"--mdns", "--mdns-name", "Library"}, true)
	if err != nil || len(rest) != 0 || cfg.MDNS != "true" || cfg.MDNSName != "Library" {
		t.Fatalf("--mdns parse: cfg=%+v rest=%v err=%v", cfg, rest, err)
	}
	cfg, _, err = parseFlags("serve", []string{"--mdns=false"}, true)
	if err != nil || cfg.MDNS != "false" {
		t.Fatalf("--mdns=false parse: cfg=%+v err=%v", cfg, err)
	}
	cfg, _, err = parseFlags("serve", nil, true)
	if err != nil || cfg.MDNS != "" {
		t.Fatalf("no flag must leave auto: cfg=%+v err=%v", cfg, err)
	}
	if _, _, err = parseFlags("serve", []string{"--mdns=maybe"}, true); err == nil {
		t.Fatal("--mdns=maybe must error")
	}
}
