package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

// Chunk M: symlinked aliases of one data directory share one lock.
func TestLockPathSymlinkAlias(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real-data")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link-data")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	a, err := lockPathFor(real)
	if err != nil {
		t.Fatal(err)
	}
	b, err := lockPathFor(link)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("lock paths differ for aliases: %q vs %q", a, b)
	}
	c, err := dataLockPathFor(link)
	if err != nil {
		t.Fatal(err)
	}
	d, err := dataLockPathFor(real)
	if err != nil {
		t.Fatal(err)
	}
	if c != d {
		t.Fatalf("data lock paths differ for aliases: %q vs %q", c, d)
	}
}

// Chunk M: restore validation rejects row-level corruption the
// schema checks cannot see.
func TestRestoreRejectsRowLevelCorruption(t *testing.T) {
	cases := map[string][]string{
		"location cycle": {
			`INSERT INTO locations(id,name) VALUES(1,'A')`,
			`INSERT INTO locations(id,name,parent_id) VALUES(2,'B',1)`,
			`UPDATE locations SET parent_id=2 WHERE id=1`,
		},
		"malformed token hash": {
			`INSERT INTO settings(key,value) VALUES('api_token_hash','bogus')
			 ON CONFLICT(key) DO UPDATE SET value='bogus'`,
		},
		"item dates out of order": {
			`UPDATE items SET created_at='2026-01-02T00:00:00Z',
			 updated_at='2026-01-01T00:00:00Z' WHERE id=1`,
		},
	}
	for name, stmts := range cases {
		t.Run(name, func(t *testing.T) {
			src := seedDataDir(t)
			conn, err := db.Open(src)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range stmts {
				if _, err := conn.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			archive := filepath.Join(t.TempDir(), "backup.db")
			if err := backup(conn, src, archive); err != nil {
				t.Fatal(err)
			}
			conn.Close()
			dest := filepath.Join(t.TempDir(), "restored")
			if err := restore(dest, archive, false); err == nil {
				t.Fatalf("corrupt backup (%s) was restored", name)
			}
		})
	}
}
