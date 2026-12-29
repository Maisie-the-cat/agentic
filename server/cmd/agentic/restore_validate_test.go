package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

// A crafted backup that keeps every expected name but changes the
// definitions must be rejected by restore validation.
func TestRestoreRejectsCraftedSchemaDefinitions(t *testing.T) {
	cases := map[string]string{
		"extra trigger": `CREATE TRIGGER evil AFTER INSERT ON items
			BEGIN DELETE FROM items; END`,
		"trigger body replaced": `DROP TRIGGER items_fts_ai`,
		"extra table":           `CREATE TABLE evil (x TEXT)`,
		"extra view":            `CREATE VIEW evil AS SELECT * FROM items`,
		"extra index":           `CREATE INDEX evil_idx ON items(title)`,
		"extra unique index":    `CREATE UNIQUE INDEX evil_uq ON items(title)`,
	}
	for name, stmt := range cases {
		t.Run(name, func(t *testing.T) {
			src := seedDataDir(t)
			conn, err := db.Open(src)
			if err != nil {
				t.Fatal(err)
			}
			if name == "trigger body replaced" {
				if _, err := conn.Exec(stmt); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(`CREATE TRIGGER items_fts_ai AFTER INSERT ON items
					BEGIN DELETE FROM settings; END`); err != nil {
					t.Fatal(err)
				}
			} else if _, err := conn.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(t.TempDir(), "backup.db")
			if err := backup(conn, src, archive); err != nil {
				t.Fatal(err)
			}
			conn.Close()
			dest := filepath.Join(t.TempDir(), "restored")
			if err := restore(dest, archive, false); err == nil {
				t.Fatalf("crafted backup (%s) was restored", name)
			}
		})
	}

	// Non-unique index squatting on the one-active-loan name.
	t.Run("index definition weakened", func(t *testing.T) {
		src := seedDataDir(t)
		conn, err := db.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`DROP INDEX idx_loans_one_active`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`CREATE INDEX idx_loans_one_active ON loans(item_id)`); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(t.TempDir(), "backup.db")
		if err := backup(conn, src, archive); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		if err := restore(filepath.Join(t.TempDir(), "restored"), archive, false); err == nil {
			t.Fatal("backup with weakened idx_loans_one_active was restored")
		}
	})

	// Column retyped (title as BLOB) with everything else intact.
	t.Run("column retyped", func(t *testing.T) {
		src := seedDataDir(t)
		conn, err := db.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		// Rename via a rebuilt categories table with a wrong type.
		for _, stmt := range []string{
			`ALTER TABLE categories RENAME TO categories_old`,
			`CREATE TABLE categories (
			   id INTEGER PRIMARY KEY AUTOINCREMENT,
			   name BLOB NOT NULL CHECK (length(name) > 0),
			   name_fold TEXT NOT NULL DEFAULT '',
			   icon TEXT NOT NULL DEFAULT '',
			   color TEXT NOT NULL DEFAULT '',
			   created_at TEXT NOT NULL)`,
			`INSERT INTO categories SELECT * FROM categories_old`,
			`DROP TABLE categories_old`,
			`CREATE UNIQUE INDEX idx_categories_name_fold ON categories(name_fold)`,
		} {
			if _, err := conn.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		archive := filepath.Join(t.TempDir(), "backup.db")
		if err := backup(conn, src, archive); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		if err := restore(filepath.Join(t.TempDir(), "restored"), archive, false); err == nil {
			t.Fatal("backup with retyped column was restored")
		}
	})
}

func TestDoctorReadOnlyAndSharedLock(t *testing.T) {
	src := seedDataDir(t)
	conn, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(conn, db.TokenHashKey, "hash"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	// Doctor passes on a healthy directory and creates no WAL/SHM
	// side files beyond what already exists.
	before, _ := os.ReadDir(src)
	if err := doctorCmd([]string{"--data-dir", src}); err != nil {
		t.Fatalf("doctor: %v", err)
	}
	after, _ := os.ReadDir(src)
	beforeNames := map[string]bool{}
	for _, e := range before {
		beforeNames[e.Name()] = true
	}
	for _, e := range after {
		// SQLite may create transient WAL side files even for a
		// read-only connection; anything else is a mutation.
		if !beforeNames[e.Name()] && e.Name() != "agentic.db-shm" && e.Name() != "agentic.db-wal" {
			t.Fatalf("doctor created file %s", e.Name())
		}
	}
	// While the exclusive data lock is held (a restore), token and
	// doctor must refuse rather than race the swap.
	lockPath, err := dataLockPathFor(src)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := acquireDataDirLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	if err := tokenCmd([]string{"--data-dir", src}); err == nil {
		t.Fatal("token ran under exclusive data lock")
	}
	if err := doctorCmd([]string{"--data-dir", src}); err == nil {
		t.Fatal("doctor ran under exclusive data lock")
	}
	if err := backupCmd([]string{filepath.Join(t.TempDir(), "b.db"), "--data-dir", src}); err == nil {
		t.Fatal("backup ran under exclusive data lock")
	}
}
