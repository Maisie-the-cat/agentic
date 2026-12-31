// Package db opens the SQLite database and applies migrations.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

//go:embed migrations.sql
var migrations string

const TokenHashKey = "api_token_hash"

// SchemaVersion is stored in PRAGMA user_version. Version 2 added
// Unicode name_fold uniqueness columns and CHECK constraints on
// items (price/rating bounds). Version 3 added the crash_reports
// table for opt-in local crash reporting (additive only; it is
// deliberately not a CoreTable, so backup/token/doctor still open
// a version-2 database and a version-2 backup still restores —
// the table appears on first serve). A database already at SchemaVersion
// is opened without re-running migrations or repair statements, so
// startup (and read-mostly commands) do not take a write lock or
// rewrite triggers on every run.
const SchemaVersion = 3

// MaxPriceCents bounds purchase_price_cents (£/€/$1 billion in minor
// units). Without a bound, a single huge price could overflow the
// int64 SUM in /stats. Enforced in validation and by a CHECK
// constraint; keep the literal in migrations.sql in sync.
const MaxPriceCents = 100_000_000_000

// MarkerFile identifies a directory as an agentic data directory.
// Restore refuses to rename a non-empty directory that has neither
// this marker nor an agentic.db, so a typo'd --data-dir cannot move
// an unrelated directory aside.
const MarkerFile = ".agentic-data-dir"

const seededKey = "seeded_default_categories"

var defaultCategories = []struct{ name, icon, color string }{
	{"Books", "book", "#4e79a7"},
	{"DVDs", "disc", "#f28e2b"},
	{"Games", "gamepad", "#59a14f"},
	{"Music", "music", "#e15759"},
	{"Other", "box", "#bab0ac"},
}

// CoreTables are the tables every agentic database must have.
var CoreTables = []string{"categories", "locations", "items", "tags", "item_tags", "photos", "loans", "settings"}

// FTSTriggerSQL mirrors the trigger definitions in migrations.sql.
// Import drops the triggers for the bulk load and recreates them;
// it prefers the definitions captured from sqlite_master and falls
// back to these if a trigger is missing.
var FTSTriggerSQL = []string{
	`CREATE TRIGGER items_fts_ai AFTER INSERT ON items BEGIN
  INSERT INTO items_fts(rowid, title, creator, notes, barcode, isbn)
  VALUES (new.id, new.title, new.creator, new.notes, new.barcode, new.isbn);
END`,
	`CREATE TRIGGER items_fts_ad AFTER DELETE ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, title, creator, notes, barcode, isbn)
  VALUES ('delete', old.id, old.title, old.creator, old.notes, old.barcode, old.isbn);
END`,
	`CREATE TRIGGER items_fts_au AFTER UPDATE OF title, creator, notes, barcode, isbn ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, title, creator, notes, barcode, isbn)
  VALUES ('delete', old.id, old.title, old.creator, old.notes, old.barcode, old.isbn);
  INSERT INTO items_fts(rowid, title, creator, notes, barcode, isbn)
  VALUES (new.id, new.title, new.creator, new.notes, new.barcode, new.isbn);
END`,
}

// FoldName returns the Unicode simple case fold of s: every rune is
// replaced by the smallest rune in its SimpleFold orbit, so "Éclair",
// "éclair" and "ÉCLAIR" all fold alike (likewise Σ/ς/σ, K/K, ſ/s).
// This is the single folding rule used for category/tag uniqueness
// in the database (name_fold columns), in import validation and in
// tag de-duplication, replacing the previous mix of SQLite's
// ASCII-only COLLATE NOCASE and Go's strings.ToLower, which
// disagreed and could make an export unimportable. It does not do
// full folding (ß stays ß, not "ss") or normalisation (a precomposed
// É and e+combining-acute remain distinct), but it is applied
// consistently everywhere, which is what round-tripping needs.
func FoldName(s string) string {
	return strings.Map(func(r rune) rune {
		min := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < min {
				min = f
			}
		}
		return min
	}, s)
}

// DSN builds a SQLite URI for path. The path is URL-escaped so data
// directories containing '?', '#', '%' or spaces open the intended
// file with the intended pragmas. Exported for restore validation.
func DSN(path string, readOnly bool) string {
	q := url.Values{}
	q.Set("_txlock", "immediate")
	pragmas := []string{
		"foreign_keys(1)", "busy_timeout(5000)",
		// cache_size/mmap_size are PER CONNECTION and the pool holds
		// up to 4: keep them modest (4 MiB cache, 16 MiB mmap each)
		// so a small home server does not reserve 4x a large budget.
		"cache_size(-4000)", "temp_store(MEMORY)", "mmap_size(16777216)",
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

func openPool(path string) (*sql.DB, error) {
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
	return conn, nil
}

func schemaVersion(conn *sql.DB) (int, error) {
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func checkCoreTables(q interface {
	QueryRow(query string, args ...any) *sql.Row
}) error {
	for _, table := range CoreTables {
		var n int
		if err := q.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("missing table %s; this does not look like an agentic database", table)
		}
	}
	return nil
}

// SyncTriggerSQL mirrors the delta-sync triggers in migrations.sql.
// Import drops and recreates them around its bulk load (then leaves a
// single 'reset' change), and restore validation compares trigger
// bodies against these canonical definitions.
var SyncTriggerSQL = []string{
	`CREATE TRIGGER sync_items_ai AFTER INSERT ON items BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_items_au AFTER UPDATE ON items BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_items_ad AFTER DELETE ON items BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_categories_ai AFTER INSERT ON categories BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('category',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_categories_au AFTER UPDATE ON categories BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('category',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_categories_ad AFTER DELETE ON categories BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('category',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_locations_ai AFTER INSERT ON locations BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_locations_au AFTER UPDATE ON locations BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_locations_ad AFTER DELETE ON locations BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_tags_ai AFTER INSERT ON tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('tag',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_tags_au AFTER UPDATE ON tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('tag',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_tags_ad AFTER DELETE ON tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('tag',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_loans_ai AFTER INSERT ON loans BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('loan',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_loans_au AFTER UPDATE ON loans BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('loan',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_loans_ad AFTER DELETE ON loans BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('loan',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_photos_ai AFTER INSERT ON photos BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('photo',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_photos_au AFTER UPDATE ON photos BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('photo',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_photos_ad AFTER DELETE ON photos BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('photo',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_item_tags_ai AFTER INSERT ON item_tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_item_tags_au AFTER UPDATE ON item_tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_item_tags_ad AFTER DELETE ON item_tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',old.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_item_visibility_ai AFTER INSERT ON item_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_item_visibility_au AFTER UPDATE ON item_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_item_visibility_ad AFTER DELETE ON item_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',old.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_location_visibility_ai AFTER INSERT ON location_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.location_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_location_visibility_au AFTER UPDATE ON location_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.location_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
	`CREATE TRIGGER sync_location_visibility_ad AFTER DELETE ON location_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',old.location_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`,
}

// auxObjects are the non-core tables and their indexes, with the
// same definitions as migrations.sql (keep in sync). They are not
// CoreTables: backup/token/doctor (OpenExisting) and restore accept
// a database without them, and Open recreates any that are missing
// at the current schema version instead of leaving the endpoints
// that use them broken. Core tables are never recreated this way:
// a missing core table means the file is not a usable agentic
// database, and silently inventing an empty inventory would hide
// that.
var auxObjects = []struct {
	kind, name, ddl string
}{
	{"table", "idempotency_keys", `CREATE TABLE IF NOT EXISTS idempotency_keys (
  key TEXT NOT NULL,
  method TEXT NOT NULL,
  path TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  status INTEGER NOT NULL DEFAULT 0,
  content_type TEXT NOT NULL DEFAULT '',
  response_body BLOB,
  created_at TEXT NOT NULL,
  owner_token TEXT NOT NULL DEFAULT '',
  lease_expires_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (key, method, path)
)`},
	{"index", "idx_idempotency_created",
		`CREATE INDEX IF NOT EXISTS idx_idempotency_created ON idempotency_keys(created_at)`},
	{"table", "crash_reports", `CREATE TABLE IF NOT EXISTS crash_reports (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  client_report_id TEXT NOT NULL DEFAULT '',
  occurred_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  app_version TEXT NOT NULL DEFAULT '',
  android_version TEXT NOT NULL DEFAULT '',
  device_model TEXT NOT NULL DEFAULT '',
  exception_type TEXT NOT NULL DEFAULT '',
  stack_trace TEXT NOT NULL CHECK (length(stack_trace) > 0)
)`},
	{"index", "idx_crash_reports_client_id",
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_crash_reports_client_id ON crash_reports(client_report_id) WHERE client_report_id <> ''`},
	{"index", "idx_crash_reports_created",
		`CREATE INDEX IF NOT EXISTS idx_crash_reports_created ON crash_reports(created_at DESC, id DESC)`},
	{"table", "household_users", `CREATE TABLE IF NOT EXISTS household_users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL CHECK (length(name) > 0),
  name_fold TEXT NOT NULL DEFAULT '',
  token_hash TEXT NOT NULL CHECK (length(token_hash) > 0),
  role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('member','readonly')),
  created_at TEXT NOT NULL,
  revoked_at TEXT NOT NULL DEFAULT ''
)`},
	{"index", "idx_household_users_name_fold", `CREATE UNIQUE INDEX IF NOT EXISTS idx_household_users_name_fold ON household_users(name_fold)`},
	{"index", "idx_household_users_token_hash", `CREATE UNIQUE INDEX IF NOT EXISTS idx_household_users_token_hash ON household_users(token_hash)`},
	{"table", "item_visibility", `CREATE TABLE IF NOT EXISTS item_visibility (
  item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
  owner_id INTEGER REFERENCES household_users(id) ON DELETE SET NULL,
  visibility TEXT NOT NULL DEFAULT 'shared' CHECK (visibility IN ('shared','private'))
)`},
	{"index", "idx_item_visibility_owner", `CREATE INDEX IF NOT EXISTS idx_item_visibility_owner ON item_visibility(owner_id, visibility)`},
	{"table", "location_visibility", `CREATE TABLE IF NOT EXISTS location_visibility (
  location_id INTEGER PRIMARY KEY REFERENCES locations(id) ON DELETE CASCADE,
  owner_id INTEGER REFERENCES household_users(id) ON DELETE SET NULL,
  visibility TEXT NOT NULL DEFAULT 'shared' CHECK (visibility IN ('shared','private'))
)`},
	{"index", "idx_location_visibility_owner", `CREATE INDEX IF NOT EXISTS idx_location_visibility_owner ON location_visibility(owner_id, visibility)`},
	{"table", "sync_changes", `CREATE TABLE IF NOT EXISTS sync_changes (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  entity TEXT NOT NULL CHECK (length(entity) > 0),
  entity_id INTEGER NOT NULL,
  action TEXT NOT NULL CHECK (action IN ('upsert','delete','reset')),
  changed_at TEXT NOT NULL
)`},
	{"index", "idx_sync_changes_entity", `CREATE INDEX IF NOT EXISTS idx_sync_changes_entity ON sync_changes(entity, entity_id, seq)`},
	{"table", "web_sessions", `CREATE TABLE IF NOT EXISTS web_sessions (
  token_hash TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL DEFAULT 0,
  token_fingerprint TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
)`},
	{"index", "idx_web_sessions_expires", `CREATE INDEX IF NOT EXISTS idx_web_sessions_expires ON web_sessions(expires_at)`},
	{"index", "idx_web_sessions_user", `CREATE INDEX IF NOT EXISTS idx_web_sessions_user ON web_sessions(user_id, created_at)`},
	{"trigger", "sync_items_ai", `CREATE TRIGGER IF NOT EXISTS sync_items_ai AFTER INSERT ON items BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_items_au", `CREATE TRIGGER IF NOT EXISTS sync_items_au AFTER UPDATE ON items BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_items_ad", `CREATE TRIGGER IF NOT EXISTS sync_items_ad AFTER DELETE ON items BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_categories_ai", `CREATE TRIGGER IF NOT EXISTS sync_categories_ai AFTER INSERT ON categories BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('category',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_categories_au", `CREATE TRIGGER IF NOT EXISTS sync_categories_au AFTER UPDATE ON categories BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('category',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_categories_ad", `CREATE TRIGGER IF NOT EXISTS sync_categories_ad AFTER DELETE ON categories BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('category',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_locations_ai", `CREATE TRIGGER IF NOT EXISTS sync_locations_ai AFTER INSERT ON locations BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_locations_au", `CREATE TRIGGER IF NOT EXISTS sync_locations_au AFTER UPDATE ON locations BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_locations_ad", `CREATE TRIGGER IF NOT EXISTS sync_locations_ad AFTER DELETE ON locations BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_tags_ai", `CREATE TRIGGER IF NOT EXISTS sync_tags_ai AFTER INSERT ON tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('tag',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_tags_au", `CREATE TRIGGER IF NOT EXISTS sync_tags_au AFTER UPDATE ON tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('tag',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_tags_ad", `CREATE TRIGGER IF NOT EXISTS sync_tags_ad AFTER DELETE ON tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('tag',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_loans_ai", `CREATE TRIGGER IF NOT EXISTS sync_loans_ai AFTER INSERT ON loans BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('loan',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_loans_au", `CREATE TRIGGER IF NOT EXISTS sync_loans_au AFTER UPDATE ON loans BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('loan',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_loans_ad", `CREATE TRIGGER IF NOT EXISTS sync_loans_ad AFTER DELETE ON loans BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('loan',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_photos_ai", `CREATE TRIGGER IF NOT EXISTS sync_photos_ai AFTER INSERT ON photos BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('photo',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_photos_au", `CREATE TRIGGER IF NOT EXISTS sync_photos_au AFTER UPDATE ON photos BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('photo',new.id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_photos_ad", `CREATE TRIGGER IF NOT EXISTS sync_photos_ad AFTER DELETE ON photos BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('photo',old.id,'delete',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_item_tags_ai", `CREATE TRIGGER IF NOT EXISTS sync_item_tags_ai AFTER INSERT ON item_tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_item_tags_au", `CREATE TRIGGER IF NOT EXISTS sync_item_tags_au AFTER UPDATE ON item_tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_item_tags_ad", `CREATE TRIGGER IF NOT EXISTS sync_item_tags_ad AFTER DELETE ON item_tags BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',old.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_item_visibility_ai", `CREATE TRIGGER IF NOT EXISTS sync_item_visibility_ai AFTER INSERT ON item_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_item_visibility_au", `CREATE TRIGGER IF NOT EXISTS sync_item_visibility_au AFTER UPDATE ON item_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',new.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_item_visibility_ad", `CREATE TRIGGER IF NOT EXISTS sync_item_visibility_ad AFTER DELETE ON item_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('item',old.item_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_location_visibility_ai", `CREATE TRIGGER IF NOT EXISTS sync_location_visibility_ai AFTER INSERT ON location_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.location_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_location_visibility_au", `CREATE TRIGGER IF NOT EXISTS sync_location_visibility_au AFTER UPDATE ON location_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',new.location_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
	{"trigger", "sync_location_visibility_ad", `CREATE TRIGGER IF NOT EXISTS sync_location_visibility_ad AFTER DELETE ON location_visibility BEGIN
  INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('location',old.location_id,'upsert',strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END`},
}

// ensureAuxTables recreates any missing auxiliary table/index. The
// common case (all present) is read-only checks, so startup still
// takes no write lock.
func ensureAuxTables(conn *sql.DB) error {
	// Columns added after the table first shipped (idempotency
	// owner/lease): add them to an existing table in place. This is
	// additive with defaults, so older binaries still work and no
	// schema-version bump (which would make older backups
	// unrestorable) is needed.
	if err := ensureIdempotencyColumns(conn); err != nil {
		return err
	}
	if err := ensureWebSessionColumns(conn); err != nil {
		return err
	}
	var missing []string
	for _, obj := range auxObjects {
		var n int
		if err := conn.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type=? AND name=?`,
			obj.kind, obj.name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			missing = append(missing, obj.ddl)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, ddl := range missing {
		if _, err := tx.Exec(ddl); err != nil {
			return fmt.Errorf("recreate missing auxiliary schema: %w", err)
		}
	}
	return tx.Commit()
}

func ensureIdempotencyColumns(conn *sql.DB) error {
	rows, err := conn.Query(`PRAGMA table_info(idempotency_keys)`)
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		cols[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(cols) == 0 {
		return nil // table missing; aux creation below makes it current
	}
	for _, col := range []struct{ name, ddl string }{
		{"owner_token", `ALTER TABLE idempotency_keys ADD COLUMN owner_token TEXT NOT NULL DEFAULT ''`},
		{"lease_expires_at", `ALTER TABLE idempotency_keys ADD COLUMN lease_expires_at TEXT NOT NULL DEFAULT ''`},
	} {
		if !cols[col.name] {
			if _, err := conn.Exec(col.ddl); err != nil {
				return fmt.Errorf("add idempotency_keys.%s: %w", col.name, err)
			}
		}
	}
	return nil
}

func ensureWebSessionColumns(conn *sql.DB) error {
	rows, err := conn.Query(`PRAGMA table_info(web_sessions)`)
	if err != nil {
		return err
	}
	found := false
	cols := 0
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		cols++
		if name == "token_fingerprint" {
			found = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if cols == 0 || found {
		return nil
	}
	_, err = conn.Exec(`ALTER TABLE web_sessions ADD COLUMN token_fingerprint TEXT NOT NULL DEFAULT ''`)
	return err
}

// Open creates the data directory, opens agentic.db inside it with WAL
// and foreign keys enabled, migrates if the schema is older than
// SchemaVersion, and seeds default categories on first run only.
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
	conn, err := openPool(path)
	if err != nil {
		return nil, err
	}
	version, err := schemaVersion(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if version > SchemaVersion {
		conn.Close()
		return nil, fmt.Errorf("database schema version %d is newer than this binary supports (%d); upgrade agentic", version, SchemaVersion)
	}
	if version == SchemaVersion {
		// Current schema: no migrations and no write transaction
		// on every startup, beyond recreating any missing
		// auxiliary tables/indexes (see ensureAuxTables).
		if err := checkCoreTables(conn); err != nil {
			conn.Close()
			return nil, err
		}
		if err := ensureAuxTables(conn); err != nil {
			conn.Close()
			return nil, err
		}
	} else if err := migrate(conn); err != nil {
		conn.Close()
		return nil, err
	} else if err := ensureAuxTables(conn); err != nil {
		// migrations.sql cannot add columns to a pre-existing
		// idempotency_keys table; ensure the owner/lease columns.
		conn.Close()
		return nil, err
	}
	// The database holds the API token hash; keep it owner-only even
	// if it was created under a permissive umask.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Chmod(path+suffix, 0o600)
	}
	writeMarker(dataDir)
	return conn, nil
}

// OpenExisting opens an already-initialised data directory without
// creating anything and without running migrations or repair
// statements. `agentic backup` and `agentic token` use it so a
// typo'd --data-dir fails loudly instead of silently creating a
// fresh empty inventory (and, for token, printing a token for a
// database the server is not using).
func OpenExisting(dataDir string) (*sql.DB, error) {
	return openExisting(dataDir, false)
}

// OpenExistingReadOnly is OpenExisting with a read-only connection
// (mode=ro, single connection): `agentic doctor` cannot write to
// or checkpoint the database it is only inspecting. (SQLite may
// still create transient -shm/-wal side files for a WAL database;
// immutable=1 would avoid that but would ignore uncheckpointed
// WAL content, which doctor must not do.)
func OpenExistingReadOnly(dataDir string) (*sql.DB, error) {
	return openExisting(dataDir, true)
}

func openExisting(dataDir string, readOnly bool) (*sql.DB, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("data directory must not be empty")
	}
	path := filepath.Join(dataDir, "agentic.db")
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("no agentic database at %s; check --data-dir (run `agentic serve` once to initialise a new data directory)", path)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, fmt.Errorf("%s is not a valid agentic database file", path)
	}
	var conn *sql.DB
	if readOnly {
		conn, err = sql.Open("sqlite", DSN(path, true))
		if err == nil {
			conn.SetMaxOpenConns(1)
		}
	} else {
		conn, err = openPool(path)
	}
	if err != nil {
		return nil, err
	}
	version, err := schemaVersion(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if version > SchemaVersion {
		conn.Close()
		return nil, fmt.Errorf("database schema version %d is newer than this binary supports (%d); upgrade agentic", version, SchemaVersion)
	}
	if err := checkCoreTables(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return conn, nil
}

func writeMarker(dataDir string) {
	path := filepath.Join(dataDir, MarkerFile)
	if _, err := os.Stat(path); err == nil {
		return
	}
	_ = os.WriteFile(path, []byte("agentic data directory\n"), 0o600)
}

func migrate(conn *sql.DB) error {
	ctx := context.Background()
	// One dedicated connection: the items rebuild needs foreign_keys
	// OFF, which is a per-connection pragma and a no-op inside a
	// transaction, so it must be toggled on the same connection
	// before BEGIN and restored before the connection returns to
	// the pool.
	c, err := conn.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer c.ExecContext(ctx, `PRAGMA foreign_keys=ON`)

	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := prepareUpgrade(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(migrations); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	// The FTS table may have been dropped/recreated around the items
	// rebuild (or be new); rebuild its content from items.
	if _, err := tx.Exec(`INSERT INTO items_fts(items_fts) VALUES('rebuild')`); err != nil {
		return fmt.Errorf("rebuild search index: %w", err)
	}
	if err := seedCategories(tx); err != nil {
		return err
	}
	// PRAGMA does not accept bound parameters, so the version is set
	// with a literal statement selected by switch — never by formatting
	// a value into SQL text. Add a case when SchemaVersion increases.
	var setVersion string
	switch SchemaVersion {
	case 3:
		setVersion = `PRAGMA user_version = 3`
	default:
		return fmt.Errorf("no literal PRAGMA statement for schema version %d", SchemaVersion)
	}
	if _, err := tx.Exec(setVersion); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	rows, err := tx.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	violations := rows.Next()
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if violations {
		return fmt.Errorf("migrate: foreign key violations present; database left unchanged")
	}
	return tx.Commit()
}

func tableExists(tx *sql.Tx, name string) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0, err
}

// foldSpec carries the full literal statements for one
// name_fold table. No SQL text is ever assembled from parts: the
// table/child names are used only for existence checks and error
// messages, never interpolated into a query.
type foldSpec struct {
	table, child   string
	tableInfoQuery string
	addFoldStmt    string
	selectQuery    string
	repointStmt    string // categories only; tags merge inline below
	deleteStmt     string
	updateFoldStmt string
}

var foldSpecs = []foldSpec{
	{
		table: "categories", child: "items",
		tableInfoQuery: `PRAGMA table_info(categories)`,
		addFoldStmt:    `ALTER TABLE categories ADD COLUMN name_fold TEXT NOT NULL DEFAULT ''`,
		selectQuery:    `SELECT id, name FROM categories ORDER BY id`,
		repointStmt:    `UPDATE items SET category_id=? WHERE category_id=?`,
		deleteStmt:     `DELETE FROM categories WHERE id=?`,
		updateFoldStmt: `UPDATE categories SET name_fold=? WHERE id=?`,
	},
	{
		table: "tags", child: "item_tags",
		tableInfoQuery: `PRAGMA table_info(tags)`,
		addFoldStmt:    `ALTER TABLE tags ADD COLUMN name_fold TEXT NOT NULL DEFAULT ''`,
		selectQuery:    `SELECT id, name FROM tags ORDER BY id`,
		deleteStmt:     `DELETE FROM tags WHERE id=?`,
		updateFoldStmt: `UPDATE tags SET name_fold=? WHERE id=?`,
	},
}

func columnExists(tx *sql.Tx, tableInfoQuery, column string) (bool, error) {
	rows, err := tx.Query(tableInfoQuery)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// prepareUpgrade brings a version-1 (or partially-created) database
// to the point where migrations.sql can run: name_fold columns added
// and backfilled with folded duplicates merged, and items rebuilt
// with CHECK constraints. On a fresh database every table is absent
// and this is a no-op.
func prepareUpgrade(tx *sql.Tx) error {
	for _, spec := range foldSpecs {
		exists, err := tableExists(tx, spec.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		hasFold, err := columnExists(tx, spec.tableInfoQuery, "name_fold")
		if err != nil {
			return err
		}
		if !hasFold {
			if _, err := tx.Exec(spec.addFoldStmt); err != nil {
				return fmt.Errorf("add %s.name_fold: %w", spec.table, err)
			}
		}
		if err := backfillFold(tx, spec); err != nil {
			return err
		}
	}
	return rebuildItemsIfNeeded(tx)
}

// backfillFold fills name_fold for every row and merges rows that
// collide under Unicode folding (possible under the old ASCII-only
// NOCASE uniqueness): the lowest id wins, references are repointed
// to it and the duplicate is deleted. Without the merge, creating
// the unique fold index would fail and the database would not open.
func backfillFold(tx *sql.Tx, spec foldSpec) error {
	rows, err := tx.Query(spec.selectQuery)
	if err != nil {
		return err
	}
	type row struct {
		id   int64
		name string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	childExists, err := tableExists(tx, spec.child)
	if err != nil {
		return err
	}
	canonical := map[string]int64{}
	for _, r := range all {
		fold := FoldName(r.name)
		if keep, dup := canonical[fold]; dup {
			if childExists {
				if spec.table == "tags" {
					// item_tags has a composite PK; ignore rows
					// that already point at the kept tag.
					if _, err := tx.Exec(`INSERT OR IGNORE INTO item_tags(item_id, tag_id)
						SELECT item_id, ? FROM item_tags WHERE tag_id=?`, keep, r.id); err != nil {
						return err
					}
					if _, err := tx.Exec(`DELETE FROM item_tags WHERE tag_id=?`, r.id); err != nil {
						return err
					}
				} else if _, err := tx.Exec(spec.repointStmt, keep, r.id); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(spec.deleteStmt, r.id); err != nil {
				return err
			}
			continue
		}
		canonical[fold] = r.id
		if _, err := tx.Exec(spec.updateFoldStmt, fold, r.id); err != nil {
			return err
		}
	}
	return nil
}

// rebuildItemsIfNeeded recreates items with the version-2 CHECK
// constraints (SQLite cannot add a CHECK to an existing table).
// Out-of-range prices/ratings written before the bounds existed are
// clamped into range rather than making the database unopenable.
func rebuildItemsIfNeeded(tx *sql.Tx) error {
	exists, err := tableExists(tx, "items")
	if err != nil || !exists {
		return err
	}
	var tableSQL string
	if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='items'`).Scan(&tableSQL); err != nil {
		return err
	}
	if strings.Contains(strings.ToUpper(tableSQL), "CHECK") {
		return nil // already version-2 shaped
	}
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS items_fts_ai`,
		`DROP TRIGGER IF EXISTS items_fts_ad`,
		`DROP TRIGGER IF EXISTS items_fts_au`,
		`DROP TABLE IF EXISTS items_fts`,
		`CREATE TABLE items_new (
		  id INTEGER PRIMARY KEY AUTOINCREMENT,
		  title TEXT NOT NULL CHECK (length(title) > 0),
		  creator TEXT NOT NULL DEFAULT '',
		  category_id INTEGER REFERENCES categories(id) ON DELETE SET NULL,
		  format TEXT NOT NULL DEFAULT '',
		  platform TEXT NOT NULL DEFAULT '',
		  condition TEXT NOT NULL DEFAULT '',
		  location_id INTEGER REFERENCES locations(id) ON DELETE SET NULL,
		  barcode TEXT NOT NULL DEFAULT '',
		  isbn TEXT NOT NULL DEFAULT '',
		  purchase_price_cents INTEGER CHECK (purchase_price_cents IS NULL OR (purchase_price_cents >= 0 AND purchase_price_cents <= 100000000000)),
		  purchase_date TEXT NOT NULL DEFAULT '',
		  purchase_source TEXT NOT NULL DEFAULT '',
		  notes TEXT NOT NULL DEFAULT '',
		  rating INTEGER CHECK (rating IS NULL OR (rating >= 0 AND rating <= 5)),
		  created_at TEXT NOT NULL,
		  updated_at TEXT NOT NULL
		)`,
		`INSERT INTO items_new(id,title,creator,category_id,format,platform,condition,
			location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
		 SELECT id,title,creator,category_id,format,platform,condition,
			location_id,barcode,isbn,
			CASE WHEN purchase_price_cents IS NULL THEN NULL
			     WHEN purchase_price_cents < 0 THEN 0
			     WHEN purchase_price_cents > 100000000000 THEN 100000000000
			     ELSE purchase_price_cents END,
			purchase_date,purchase_source,notes,
			CASE WHEN rating IS NULL THEN NULL
			     WHEN rating < 0 THEN 0
			     WHEN rating > 5 THEN 5
			     ELSE rating END,
			created_at,updated_at FROM items`,
		`DROP TABLE items`,
		`ALTER TABLE items_new RENAME TO items`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("rebuild items: %w", err)
		}
	}
	return nil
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
			if _, err := tx.Exec(`INSERT INTO categories(name,name_fold,icon,color,created_at) VALUES(?,?,?,?,?)`,
				c.name, FoldName(c.name), c.icon, c.color, now); err != nil {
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
	return GetSettingContext(context.Background(), conn, key)
}

func GetSettingContext(ctx context.Context, conn *sql.DB, key string) (string, error) {
	var v string
	err := conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func SetSetting(conn *sql.DB, key, value string) error {
	return SetSettingContext(context.Background(), conn, key, value)
}

func SetSettingContext(ctx context.Context, conn *sql.DB, key, value string) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
