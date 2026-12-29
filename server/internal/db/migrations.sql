-- Schema version 3. This file is the current-schema definition used
-- for fresh databases and for upgrading an older database (the
-- Go migration code adds/backfills the name_fold columns and rebuilds
-- items for its CHECK constraints before running this file on an
-- existing database). Keep the FTS trigger definitions in sync with
-- FTSTriggerSQL in db.go.
CREATE TABLE IF NOT EXISTS categories (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL CHECK (length(name) > 0),
  name_fold TEXT NOT NULL DEFAULT '',
  icon TEXT NOT NULL DEFAULT '',
  color TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS locations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL CHECK (length(name) > 0),
  parent_id INTEGER REFERENCES locations(id) ON DELETE SET NULL,
  notes TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS items (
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
);
CREATE INDEX IF NOT EXISTS idx_items_category ON items(category_id);
CREATE INDEX IF NOT EXISTS idx_items_location ON items(location_id);
CREATE INDEX IF NOT EXISTS idx_items_barcode ON items(barcode);
CREATE TABLE IF NOT EXISTS tags (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL CHECK (length(name) > 0),
  name_fold TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS item_tags (
  item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  tag_id INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
  PRIMARY KEY (item_id, tag_id)
);
CREATE TABLE IF NOT EXISTS photos (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  filename TEXT NOT NULL CHECK (length(filename) > 0),
  mime TEXT NOT NULL,
  size INTEGER NOT NULL CHECK (size > 0),
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS loans (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  borrower TEXT NOT NULL CHECK (length(borrower) > 0),
  loaned_at TEXT NOT NULL,
  due_at TEXT,
  returned_at TEXT,
  notes TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_loans_item_active ON loans(item_id, returned_at);
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
-- Idempotency-Key support for POST creates: a retried create (e.g.
-- an Android sync retry after a lost response) replays the stored
-- response instead of creating a duplicate. Rows are pruned after
-- 7 days and cleared by import. status 0 marks an in-flight request.
CREATE TABLE IF NOT EXISTS idempotency_keys (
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
);
CREATE INDEX IF NOT EXISTS idx_idempotency_created ON idempotency_keys(created_at);
CREATE VIRTUAL TABLE IF NOT EXISTS items_fts USING fts5(
  title, creator, notes, barcode, isbn,
  content='items', content_rowid='id'
);
CREATE TRIGGER IF NOT EXISTS items_fts_ai AFTER INSERT ON items BEGIN
  INSERT INTO items_fts(rowid, title, creator, notes, barcode, isbn)
  VALUES (new.id, new.title, new.creator, new.notes, new.barcode, new.isbn);
END;
CREATE TRIGGER IF NOT EXISTS items_fts_ad AFTER DELETE ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, title, creator, notes, barcode, isbn)
  VALUES ('delete', old.id, old.title, old.creator, old.notes, old.barcode, old.isbn);
END;
-- Only the indexed text columns need FTS maintenance; touching
-- updated_at/category/location/price/rating must not rewrite the
-- FTS row. Drop first so a version-1 database (unconditional
-- AFTER UPDATE) is upgraded to this definition.
DROP TRIGGER IF EXISTS items_fts_au;
CREATE TRIGGER items_fts_au AFTER UPDATE OF title, creator, notes, barcode, isbn ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, title, creator, notes, barcode, isbn)
  VALUES ('delete', old.id, old.title, old.creator, old.notes, old.barcode, old.isbn);
  INSERT INTO items_fts(rowid, title, creator, notes, barcode, isbn)
  VALUES (new.id, new.title, new.creator, new.notes, new.barcode, new.isbn);
END;
CREATE INDEX IF NOT EXISTS idx_items_title ON items(title COLLATE NOCASE, id);
CREATE INDEX IF NOT EXISTS idx_items_created ON items(created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_items_updated ON items(updated_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_item_tags_tag ON item_tags(tag_id, item_id);
CREATE INDEX IF NOT EXISTS idx_photos_item ON photos(item_id, id);
CREATE INDEX IF NOT EXISTS idx_locations_parent ON locations(parent_id);
CREATE INDEX IF NOT EXISTS idx_loans_active ON loans(returned_at, loaned_at DESC, id DESC);
-- Unicode case-fold uniqueness for category/tag names. SQLite's
-- COLLATE NOCASE folds ASCII only, so 'Éclair' and 'éclair' used to
-- be distinct in the database while import validation (Go) treated
-- them as duplicates, making an export unimportable. name_fold is
-- maintained by the application (db.FoldName) on every write.
CREATE UNIQUE INDEX IF NOT EXISTS idx_categories_name_fold ON categories(name_fold);
CREATE UNIQUE INDEX IF NOT EXISTS idx_tags_name_fold ON tags(name_fold);
-- Repair any duplicate active loans created before the unique index
-- existed (keep the newest, which is what the API reported as active),
-- then enforce at most one active loan per item at the database level.
UPDATE loans SET returned_at = loaned_at
 WHERE returned_at IS NULL
   AND id NOT IN (SELECT MAX(id) FROM loans WHERE returned_at IS NULL GROUP BY item_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_loans_one_active
  ON loans(item_id) WHERE returned_at IS NULL;

-- Opt-in local crash reports (schema v3): uploaded by the Android
-- client only when the user turns crash reporting on, stored only
-- on this server, scrubbed client- and server-side, pruned after
-- 90 days / beyond the newest 500 by the API. client_report_id is
-- a random per-report id so a retried upload does not duplicate;
-- the partial unique index leaves id-less reports unconstrained.
-- Not part of export/import.
CREATE TABLE IF NOT EXISTS crash_reports (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  client_report_id TEXT NOT NULL DEFAULT '',
  occurred_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  app_version TEXT NOT NULL DEFAULT '',
  android_version TEXT NOT NULL DEFAULT '',
  device_model TEXT NOT NULL DEFAULT '',
  exception_type TEXT NOT NULL DEFAULT '',
  stack_trace TEXT NOT NULL CHECK (length(stack_trace) > 0)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_crash_reports_client_id
  ON crash_reports(client_report_id) WHERE client_report_id <> '';
CREATE INDEX IF NOT EXISTS idx_crash_reports_created
  ON crash_reports(created_at DESC, id DESC);
