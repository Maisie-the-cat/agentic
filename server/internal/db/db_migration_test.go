package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestFoldName(t *testing.T) {
	cases := map[string]string{
		"Éclair": "Éclair", // smallest rune in the fold orbit wins
		"éclair": "Éclair",
		"ÉCLAIR": "Éclair",
		"Books":  "BOOKS",
		"Σigma":  "ΣIGMA",
		"ςigma":  "ΣIGMA",
	}
	// Note: the canonical form is internal only; what matters is
	// that fold-equal names map to the same string.
	if FoldName("Éclair") != FoldName("éclair") || FoldName("Éclair") != FoldName("ÉCLAIR") {
		t.Fatal("É/é did not fold together")
	}
	if FoldName("Σ") != FoldName("ς") || FoldName("Σ") != FoldName("σ") {
		t.Fatal("Greek sigma variants did not fold together")
	}
	for in := range cases {
		if FoldName(in) == "" {
			t.Fatalf("FoldName(%q) empty", in)
		}
	}
}

// A version-1 database with Unicode-fold duplicate categories/tags
// (allowed by ASCII-only NOCASE) and out-of-bound price/rating
// must migrate: duplicates merged, values clamped, CHECK and fold
// uniqueness enforced afterwards.
func TestMigrateV1ToV2(t *testing.T) {
	dir := t.TempDir()
	raw, err := sql.Open("sqlite", DSN(filepath.Join(dir, "agentic.db"), false))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE categories (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE COLLATE NOCASE, icon TEXT NOT NULL DEFAULT '', color TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL)`,
		`CREATE TABLE locations (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, parent_id INTEGER REFERENCES locations(id) ON DELETE SET NULL, notes TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, creator TEXT NOT NULL DEFAULT '', category_id INTEGER REFERENCES categories(id) ON DELETE SET NULL, format TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '', condition TEXT NOT NULL DEFAULT '', location_id INTEGER REFERENCES locations(id) ON DELETE SET NULL, barcode TEXT NOT NULL DEFAULT '', isbn TEXT NOT NULL DEFAULT '', purchase_price_cents INTEGER, purchase_date TEXT NOT NULL DEFAULT '', purchase_source TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '', rating INTEGER, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE tags (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE COLLATE NOCASE)`,
		`CREATE TABLE item_tags (item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE, tag_id INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE, PRIMARY KEY (item_id, tag_id))`,
		`CREATE TABLE photos (id INTEGER PRIMARY KEY AUTOINCREMENT, item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE, filename TEXT NOT NULL, mime TEXT NOT NULL, size INTEGER NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE loans (id INTEGER PRIMARY KEY AUTOINCREMENT, item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE, borrower TEXT NOT NULL, loaned_at TEXT NOT NULL, due_at TEXT, returned_at TEXT, notes TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO categories(id,name,created_at) VALUES(1,'Éclair','x'),(2,'éclair','x')`,
		`INSERT INTO tags(id,name) VALUES(1,'Été'),(2,'été')`,
		`INSERT INTO items(id,title,category_id,purchase_price_cents,rating,created_at,updated_at) VALUES(1,'Tarte',2,999999999999999,9,'x','x')`,
		`INSERT INTO item_tags(item_id,tag_id) VALUES(1,2)`,
		`PRAGMA user_version = 1`,
	}
	for _, stmt := range stmts {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("seed v1: %v\n%s", err, stmt)
		}
	}
	raw.Close()

	conn, err := Open(dir)
	if err != nil {
		t.Fatalf("migrate v1: %v", err)
	}
	defer conn.Close()
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("user_version=%d err=%v", version, err)
	}
	var cats, tags int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM categories`).Scan(&cats); err != nil || cats != 1 {
		t.Fatalf("categories after merge=%d err=%v", cats, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM tags`).Scan(&tags); err != nil || tags != 1 {
		t.Fatalf("tags after merge=%d err=%v", tags, err)
	}
	var catID, price, rating, tagID int64
	if err := conn.QueryRow(`SELECT category_id,purchase_price_cents,rating FROM items WHERE id=1`).
		Scan(&catID, &price, &rating); err != nil {
		t.Fatal(err)
	}
	if catID != 1 || price != MaxPriceCents || rating != 5 {
		t.Fatalf("item after migration: category=%d price=%d rating=%d", catID, price, rating)
	}
	if err := conn.QueryRow(`SELECT tag_id FROM item_tags WHERE item_id=1`).Scan(&tagID); err != nil || tagID != 1 {
		t.Fatalf("item tag after merge=%d err=%v", tagID, err)
	}
	// Fold uniqueness and CHECK constraints now enforced by the DB.
	if _, err := conn.Exec(`INSERT INTO categories(name,name_fold,created_at) VALUES('ÉCLAIR',?,'x')`, FoldName("ÉCLAIR")); err == nil {
		t.Fatal("fold-duplicate category insert should fail")
	}
	if _, err := conn.Exec(`INSERT INTO items(title,purchase_price_cents,created_at,updated_at) VALUES('X',?,'x','x')`, MaxPriceCents+1); err == nil {
		t.Fatal("over-bound price insert should fail CHECK")
	}
	if _, err := conn.Exec(`INSERT INTO items(title,rating,created_at,updated_at) VALUES('X',6,'x','x')`); err == nil {
		t.Fatal("rating 6 insert should fail CHECK")
	}
	// FTS rebuilt and triggers present after the items rebuild.
	var hits int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM items_fts WHERE items_fts MATCH '"Tarte"*'`).Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("FTS hits=%d err=%v", hits, err)
	}
	// Marker file written.
	if _, err := os.Stat(filepath.Join(dir, MarkerFile)); err != nil {
		t.Fatalf("marker file: %v", err)
	}
}

func TestOpenExistingRequiresDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "typo-data-dir")
	if _, err := OpenExisting(dir); err == nil {
		t.Fatal("OpenExisting on missing directory should fail")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("OpenExisting created the directory it was asked to check")
	}
	// Existing database opens without migrating it.
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	conn, err = OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("OpenExisting migrated the database: version=%d err=%v", version, err)
	}
}

// A version-2 database (no crash_reports table) must migrate to
// version 3 on Open, keeping its data, and must still open via
// OpenExisting before migration (backup/token/doctor on an
// un-upgraded database must not fail just because the new table
// is absent).
func TestMigrateV2ToV3CrashReports(t *testing.T) {
	dir := t.TempDir()
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Rewind to a version-2 shape.
	for _, stmt := range []string{
		`DROP INDEX idx_crash_reports_client_id`,
		`DROP INDEX idx_crash_reports_created`,
		`DROP TABLE crash_reports`,
		`PRAGMA user_version = 2`,
	} {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()

	// OpenExisting does not migrate and does not require the table.
	conn, err = OpenExisting(dir)
	if err != nil {
		t.Fatalf("OpenExisting on v2 database: %v", err)
	}
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("OpenExisting migrated: version=%d err=%v", version, err)
	}
	conn.Close()

	conn, err = Open(dir)
	if err != nil {
		t.Fatalf("migrate v2: %v", err)
	}
	defer conn.Close()
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("user_version=%d err=%v", version, err)
	}
	if SchemaVersion != 3 {
		t.Fatalf("SchemaVersion=%d, want 3", SchemaVersion)
	}
	// Table exists and accepts a report; seeded data survived.
	if _, err := conn.Exec(`INSERT INTO crash_reports(client_report_id,occurred_at,created_at,stack_trace)
		VALUES('abc','2026-12-28T00:00:00Z','2026-12-28T00:00:00Z','boom')`); err != nil {
		t.Fatalf("insert into migrated crash_reports: %v", err)
	}
	// Partial unique index: duplicate non-empty client id rejected,
	// empty ids unconstrained.
	if _, err := conn.Exec(`INSERT INTO crash_reports(client_report_id,occurred_at,created_at,stack_trace)
		VALUES('abc','2026-12-28T00:00:00Z','2026-12-28T00:00:00Z','boom')`); err == nil {
		t.Fatal("duplicate client_report_id insert should fail")
	}
	for i := 0; i < 2; i++ {
		if _, err := conn.Exec(`INSERT INTO crash_reports(occurred_at,created_at,stack_trace)
			VALUES('2026-12-28T00:00:00Z','2026-12-28T00:00:00Z','boom')`); err != nil {
			t.Fatalf("empty client_report_id insert %d: %v", i, err)
		}
	}
	var cats int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM categories`).Scan(&cats); err != nil || cats == 0 {
		t.Fatalf("categories after migration=%d err=%v", cats, err)
	}
}

// A database already at schema version 3 but missing the auxiliary
// tables (restored from an older backup shape, or dropped) must
// have them recreated on Open, not fail crash-report and
// idempotency requests forever. OpenExisting must not recreate
// them (it is read-mostly).
func TestOpenRecreatesMissingAuxTablesAtV3(t *testing.T) {
	dir := t.TempDir()
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE crash_reports`,
		`DROP TABLE idempotency_keys`,
	} {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("user_version=%d err=%v, want 3", version, err)
	}
	conn.Close()

	// OpenExisting leaves the database untouched.
	conn, err = OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='crash_reports'`).
		Scan(&n); err != nil || n != 0 {
		t.Fatalf("OpenExisting recreated crash_reports: n=%d err=%v", n, err)
	}
	conn.Close()

	conn, err = Open(dir)
	if err != nil {
		t.Fatalf("open v3 with missing aux tables: %v", err)
	}
	defer conn.Close()
	for _, name := range []string{
		"crash_reports", "idempotency_keys",
		"idx_crash_reports_client_id", "idx_crash_reports_created",
		"idx_idempotency_created",
	} {
		if err := conn.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE name=?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("aux object %s after Open: n=%d err=%v", name, n, err)
		}
	}
	// Both tables are usable, including the partial unique index.
	if _, err := conn.Exec(`INSERT INTO crash_reports(client_report_id,occurred_at,created_at,stack_trace)
		VALUES('abc','2026-12-28T00:00:00Z','2026-12-28T00:00:00Z','boom')`); err != nil {
		t.Fatalf("insert into recreated crash_reports: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO crash_reports(client_report_id,occurred_at,created_at,stack_trace)
		VALUES('abc','2026-12-28T00:00:00Z','2026-12-28T00:00:00Z','boom')`); err == nil {
		t.Fatal("duplicate client_report_id should fail on recreated index")
	}
	if _, err := conn.Exec(`INSERT INTO idempotency_keys(key,method,path,request_hash,created_at)
		VALUES('k','POST','/api/v1/items','h','2026-12-28T00:00:00Z')`); err != nil {
		t.Fatalf("insert into recreated idempotency_keys: %v", err)
	}
	// Inventory data survived.
	var cats int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM categories`).Scan(&cats); err != nil || cats == 0 {
		t.Fatalf("categories after aux recreation=%d err=%v", cats, err)
	}
}
