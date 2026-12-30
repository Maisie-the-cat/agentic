package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/api"
	"github.com/Maisie-the-cat/agentic/server/internal/config"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func TestAutomaticBackupRetentionAndRestoreTest(t *testing.T) {
	dataDir := t.TempDir()
	conn, err := db.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`INSERT INTO items(title,created_at,updated_at) VALUES('Dune',?,?)`,
		time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(t.TempDir(), "backups")
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg := config.Config{DataDir: dataDir, BackupDir: backupDir}
	srv := &api.Server{DB: conn, DataDir: dataDir}

	// Seed two old automatic backups and one unrelated file; retain=2
	// must prune the oldest automatic ones and never touch the rest.
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	for _, name := range []string{"agentic-auto-20200101-000000.tar.gz", "agentic-auto-20200102-000000.tar.gz"} {
		p := filepath.Join(backupDir, name)
		if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(backupDir, "my-own-backup.tar.gz")
	if err := os.WriteFile(keep, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	runBackupCheck(context.Background(), conn, cfg, time.Hour, 2, srv, log)

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	var autos []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), autoBackupPrefix) {
			autos = append(autos, e.Name())
		}
	}
	if len(autos) != 2 {
		t.Fatalf("automatic backups after retention: %v, want 2", autos)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated file was pruned: %v", err)
	}
	lastPath, _ := db.GetSetting(conn, "last_backup_path")
	if lastPath == "" {
		t.Fatal("last_backup_path not recorded")
	}
	if err := verifyBackupFile(lastPath); err != nil {
		t.Fatalf("automatic backup fails restore test: %v", err)
	}
	if v, _ := db.GetSetting(conn, "last_restore_test_at"); v == "" {
		t.Fatal("last_restore_test_at not recorded")
	}
	if v, _ := db.GetSetting(conn, "last_backup_error"); v != "" {
		t.Fatalf("last_backup_error = %q, want empty", v)
	}

	// A corrupt backup must fail the restore test.
	corrupt := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	if err := os.WriteFile(corrupt, []byte("not a tarball"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupFile(corrupt); err == nil {
		t.Fatal("corrupt backup passed restore test")
	}
	// Not due again immediately: second check writes no new backup.
	runBackupCheck(context.Background(), conn, cfg, time.Hour, 2, srv, log)
	entries, _ = os.ReadDir(backupDir)
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), autoBackupPrefix) {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("second check created another backup: %d autos", count)
	}
}
