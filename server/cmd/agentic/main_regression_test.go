package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/config"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func TestRestoreGuardsArbitraryDirectories(t *testing.T) {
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

	// A non-empty directory that is not an agentic data directory
	// must be refused even with --force, and left untouched.
	victim := filepath.Join(t.TempDir(), "documents")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "important.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := restore(victim, archive, true); err == nil {
		t.Fatal("restore over non-agentic directory should be refused")
	}
	if data, err := os.ReadFile(filepath.Join(victim, "important.txt")); err != nil || string(data) != "keep" {
		t.Fatalf("victim directory was touched: %q err=%v", data, err)
	}

	// Home directory and root are refused.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := restore(home, archive, true); err == nil {
		t.Fatal("restore over home directory should be refused")
	}
	if err := restore(string(filepath.Separator), archive, true); err == nil {
		t.Fatal("restore over filesystem root should be refused")
	}

	// Symlink destination is refused.
	real := seedDataDir(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := restore(link, archive, true); err == nil {
		t.Fatal("restore over symlink should be refused")
	}

	// Empty directory is a valid destination.
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := restore(empty, archive, false); err != nil {
		t.Fatalf("restore into empty directory: %v", err)
	}
}

func TestRestoreRefusesWhileServerLockHeld(t *testing.T) {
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

	dest := filepath.Join(t.TempDir(), "data")
	lockPath, err := lockPathFor(dest)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := acquireDataDirLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	if err := restore(dest, archive, false); err == nil ||
		!strings.Contains(err.Error(), "in use") {
		t.Fatalf("restore under held lock: err=%v", err)
	}
}

func TestBackupExcludesOrphanPhotosAndTokenRequiresExisting(t *testing.T) {
	src := seedDataDir(t)
	orphan := filepath.Join(src, "photos", "orphan.jpg")
	if err := os.WriteFile(orphan, []byte("orphan-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := backup(conn, src, archive); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, hdr.Name)
	}
	joined := strings.Join(names, ",")
	if strings.Contains(joined, "orphan.jpg") {
		t.Fatalf("orphan photo included in backup: %s", joined)
	}
	if !strings.Contains(joined, "photos/cover.jpg") {
		t.Fatalf("referenced photo missing from backup: %s", joined)
	}

	// token/backup with a typo'd data dir fail and create nothing.
	typo := filepath.Join(t.TempDir(), "nope")
	if err := tokenCmd([]string{"--data-dir", typo}); err == nil {
		t.Fatal("token with missing data dir should fail")
	}
	if err := backupCmd([]string{filepath.Join(t.TempDir(), "b.db"), "--data-dir", typo}); err == nil {
		t.Fatal("backup with missing data dir should fail")
	}
	if _, err := os.Stat(typo); !os.IsNotExist(err) {
		t.Fatal("typo'd data dir was created")
	}
}

// Fresh install: `agentic token` with no explicit data directory
// initialises the default data directory (the documented
// token-before-first-service flow), while an explicitly chosen
// missing directory still fails and creates nothing.
func TestTokenInitialisesDefaultDataDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg"))
	t.Setenv("APPDATA", filepath.Join(home, "appdata"))
	t.Setenv("AGENTIC_DATA_DIR", "")
	t.Setenv("AGENTIC_TOKEN", "")

	if err := tokenCmd(nil); err != nil {
		t.Fatalf("token on fresh default data dir: %v", err)
	}
	dataDir := config.DefaultDataDir()
	if _, err := os.Stat(filepath.Join(dataDir, "agentic.db")); err != nil {
		t.Fatalf("default database not created: %v", err)
	}
	// Second run rotates against the now-existing database.
	if err := tokenCmd(nil); err != nil {
		t.Fatalf("token rotation after init: %v", err)
	}
	// Explicitly chosen missing directory (env form) still fails.
	typo := filepath.Join(home, "nope")
	t.Setenv("AGENTIC_DATA_DIR", typo)
	if err := tokenCmd(nil); err == nil {
		t.Fatal("token with missing AGENTIC_DATA_DIR should fail")
	}
	if _, err := os.Stat(typo); !os.IsNotExist(err) {
		t.Fatal("explicit missing data dir was created")
	}
}

func TestRestoreDBOnlyDropsPhotoRowsWithWarning(t *testing.T) {
	src := seedDataDir(t) // has a referenced photo file
	conn, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.db") // database only
	if err := backup(conn, src, archive); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	dest := filepath.Join(t.TempDir(), "restored")
	if err := restore(dest, archive, false); err != nil {
		t.Fatalf("db-only restore: %v", err)
	}
	conn, err = db.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var photos int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM photos`).Scan(&photos); err != nil || photos != 0 {
		t.Fatalf("photo rows after db-only restore=%d err=%v, want dropped", photos, err)
	}
	var items int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items); err != nil || items != 1 {
		t.Fatalf("items after restore=%d err=%v", items, err)
	}
}

// The backup destination is a bound VACUUM INTO parameter, so a
// path containing a single quote (which the old string-escaping
// code had to special-case) works unchanged.
func TestBackupToPathWithSingleQuote(t *testing.T) {
	src := seedDataDir(t)
	conn, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	archive := filepath.Join(t.TempDir(), "sam's backup.db")
	if err := backup(conn, src, archive); err != nil {
		t.Fatalf("backup to quoted path: %v", err)
	}
	if _, err := os.Stat(archive); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}
}
