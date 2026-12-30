// Delta sync for offline clients.
//
// GET /api/v1/sync                     -> full visible snapshot
// GET /api/v1/sync?since=<cursor>      -> changes after the cursor
// GET /api/v1/sync?since=<cursor>&limit=500
//
// The cursor is opaque to clients (currently base64url of "v1:<seq>",
// where seq is the sync_changes autoincrement; a plain integer is
// also accepted). Every entity write — API, import, CLI — appends to
// sync_changes via SQLite triggers, so no write path can forget to
// record a change. Deletes are tombstones (action="delete",
// data=null) and are retained until pruning (see PruneSyncChanges);
// a cursor older than the pruned floor, ahead of the server, or
// crossing an import "reset" change gets a fresh snapshot with
// reset_required=true instead of a silently incomplete delta.
//
// Changes within one page are coalesced to the latest change per
// entity and carry the entity's current snapshot (not a historical
// one): apply a page atomically, then store next_cursor. An upsert
// for an entity that has since become private to another household
// member is delivered to this principal as a delete tombstone, so
// cached copies are evicted. ETag/If-None-Match: when the client is
// already at the head cursor, a matching ETag yields 304.
package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

func encodeCursor(seq int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte("v1:" + strconv.FormatInt(seq, 10)))
}

func decodeCursor(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, n >= 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		// Tolerate padded standard base64 from other clients.
		raw, err = base64.URLEncoding.DecodeString(s)
		if err != nil {
			return 0, false
		}
	}
	v, ok := strings.CutPrefix(string(raw), "v1:")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil && n >= 0
}

type syncChange struct {
	Seq       int64  `json:"seq"`
	Entity    string `json:"entity"`
	ID        int64  `json:"id"`
	Action    string `json:"action"` // upsert | delete
	ChangedAt string `json:"changed_at"`
	Data      any    `json:"data"`
}

type syncTombstone struct {
	Entity    string `json:"entity"`
	ID        int64  `json:"id"`
	Seq       int64  `json:"seq"`
	ChangedAt string `json:"changed_at"`
}

func (s *Server) syncHead(ctx context.Context, q querier) (maxSeq, floor int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM sync_changes`).Scan(&maxSeq)
	if err != nil {
		return 0, 0, err
	}
	var floorStr string
	err = q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='sync_floor_seq'`).Scan(&floorStr)
	if err == sql.ErrNoRows {
		return maxSeq, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	floor, err = strconv.ParseInt(floorStr, 10, 64)
	if err != nil || floor < 0 {
		// A corrupt floor must not read as 0 (which would serve a
		// silently incomplete delta); fail the request instead.
		return 0, 0, fmt.Errorf("corrupt sync_floor_seq %q", floorStr)
	}
	return maxSeq, floor, nil
}

func (s *Server) syncChanges(w http.ResponseWriter, r *http.Request) {
	// Admission: a snapshot materialises the whole visible
	// inventory in memory, so bound concurrent syncs (503 +
	// Retry-After beyond that) instead of letting a few clients
	// exhaust memory/connections.
	release := s.acquireHeavy(r.Context(), w, "sync")
	if release == nil {
		return
	}
	defer release()
	ctx := r.Context()
	p := principalFrom(ctx)
	limit := 500
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, 400, "validation", "limit must be a positive integer")
			return
		}
		limit = min(n, 1000)
	}
	sinceRaw := r.URL.Query().Get("since")
	since, ok := decodeCursor(sinceRaw)
	if !ok {
		writeErr(w, 400, "validation", "since is not a valid sync cursor")
		return
	}

	var resp map[string]any
	var etag string
	notModified := false
	streamed := false
	err := s.readSnapshot(ctx, func(q querier) error {
		maxSeq, floor, err := s.syncHead(ctx, q)
		if err != nil {
			return err
		}
		etag = fmt.Sprintf(`"sync-%d-%d"`, p.ID, maxSeq)
		if sinceRaw != "" && since == maxSeq && maxSeq > 0 {
			if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
				notModified = true
				return nil
			}
		}
		reset := sinceRaw == "" || since == 0 || since > maxSeq || since < floor
		if !reset {
			var resets int
			if err := q.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM sync_changes WHERE seq>? AND action='reset'`, since).Scan(&resets); err != nil {
				return err
			}
			reset = resets > 0
		}
		if reset {
			w.Header().Set("ETag", etag)
			streamed = true
			return s.streamSyncSnapshot(ctx, q, p, w, maxSeq, sinceRaw != "" && since != 0)
		}
		rows, err := q.QueryContext(ctx,
			`SELECT seq,entity,entity_id,action,changed_at FROM sync_changes
			 WHERE seq>? ORDER BY seq LIMIT ?`, since, limit+1)
		if err != nil {
			return err
		}
		var raw []syncRawChange
		for rows.Next() {
			var c syncRawChange
			if err := rows.Scan(&c.seq, &c.entity, &c.id, &c.action, &c.changedAt); err != nil {
				rows.Close()
				return err
			}
			raw = append(raw, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		hasMore := len(raw) > limit
		if hasMore {
			raw = raw[:limit]
		}
		nextSeq := since
		if len(raw) > 0 {
			nextSeq = raw[len(raw)-1].seq
		}
		// Coalesce to the latest change per entity in this page.
		latest := map[string]int{}
		for i, c := range raw {
			latest[c.entity+"/"+strconv.FormatInt(c.id, 10)] = i
		}
		// Batch-load current entity snapshots (one query per entity
		// type, not ~5 per change).
		batched, err := s.syncEntityDataBatch(ctx, q, p, raw, latest)
		if err != nil {
			return err
		}
		changes := []syncChange{}
		tombstones := []syncTombstone{}
		for i, c := range raw {
			if latest[c.entity+"/"+strconv.FormatInt(c.id, 10)] != i {
				continue
			}
			ch := syncChange{Seq: c.seq, Entity: c.entity, ID: c.id, Action: c.action, ChangedAt: c.changedAt}
			if c.action == "upsert" {
				entry := batched[c.entity+"/"+strconv.FormatInt(c.id, 10)]
				if entry.visible {
					data := entry.data
					ch.Data = data
				} else {
					// Deleted since, or became private to someone
					// else: evict from this client's cache.
					ch.Action = "delete"
				}
			}
			if ch.Action == "delete" {
				tombstones = append(tombstones, syncTombstone{Entity: ch.Entity, ID: ch.ID, Seq: ch.Seq, ChangedAt: ch.ChangedAt})
			}
			changes = append(changes, ch)
		}
		if hasMore {
			etag = "" // only a head response is revalidatable
		} else {
			etag = fmt.Sprintf(`"sync-%d-%d"`, p.ID, nextSeq)
		}
		resp = map[string]any{
			"mode": "delta", "reset_required": false, "limit": limit,
			"cursor": encodeCursor(since), "next_cursor": encodeCursor(nextSeq),
			"has_more": hasMore, "changes": changes, "tombstones": tombstones,
		}
		return nil
	})
	if err != nil {
		if streamed {
			s.logger().Error("sync snapshot failed mid-stream", "err", err)
			return
		}
		s.fail(w, err)
		return
	}
	if streamed {
		return
	}
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	if notModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, 200, resp)
}

// streamSyncSnapshot writes the snapshot response incrementally
// inside the read transaction: items in keyset batches of 500
// (enriched per batch), other sections row by row. Previously the
// whole visible inventory was materialised as Go values and then
// marshalled as one map, so snapshot memory was proportional to
// inventory size (notes alone can be 10k chars x 100k items).
func (s *Server) streamSyncSnapshot(ctx context.Context, q querier, p principal, w http.ResponseWriter, maxSeq int64, resetRequired bool) error {
	frag, fragArgs := p.visibleItemSQL()
	enc := json.NewEncoder(w)
	raw := func(v string) error {
		_, err := w.Write([]byte(v))
		return err
	}
	flush := func() {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	// section streams one JSON array; scan returns the value to encode.
	section := func(name string, first bool, query string, args []any, scan func(*sql.Rows) (any, error)) error {
		prefix := ","
		if first {
			prefix = ""
		}
		if err := raw(prefix + `"` + name + `":[`); err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			v, err := scan(rows)
			if err != nil {
				return err
			}
			if n > 0 {
				if err := raw(","); err != nil {
					return err
				}
			}
			if err := enc.Encode(v); err != nil {
				return err
			}
			if n++; n%500 == 0 {
				flush()
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return raw("]")
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	header, _ := json.Marshal(struct {
		Mode          string `json:"mode"`
		ResetRequired bool   `json:"reset_required"`
		Cursor        string `json:"cursor"`
		NextCursor    string `json:"next_cursor"`
		HasMore       bool   `json:"has_more"`
	}{"snapshot", resetRequired, encodeCursor(maxSeq), encodeCursor(maxSeq), false})
	if err := raw(string(header[:len(header)-1]) + `,"snapshot":{`); err != nil {
		return err
	}

	// Items, keyset-batched.
	if err := raw(`"items":[`); err != nil {
		return err
	}
	var lastID int64
	firstItem := true
	for {
		args := append(append([]any{}, fragArgs...), lastID)
		rows, err := q.QueryContext(ctx, `SELECT `+itemCols+itemFrom+` WHERE `+frag+` AND items.id>? ORDER BY items.id LIMIT 500`, args...)
		if err != nil {
			return err
		}
		var batch []*models.Item
		for rows.Next() {
			it, err := scanItem(rows)
			if err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		if err := s.enrichBatch(ctx, q, batch); err != nil {
			return err
		}
		for _, it := range batch {
			if !firstItem {
				if err := raw(","); err != nil {
					return err
				}
			}
			firstItem = false
			if err := enc.Encode(it); err != nil {
				return err
			}
		}
		lastID = batch[len(batch)-1].ID
		flush()
		if len(batch) < 500 {
			break
		}
	}
	if err := raw("]"); err != nil {
		return err
	}

	if err := section("categories", false,
		`SELECT categories.id,categories.name,categories.icon,categories.color,categories.created_at FROM categories WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM items WHERE items.category_id=categories.id)
		OR EXISTS (SELECT 1 FROM items WHERE items.category_id=categories.id
			AND NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
				AND v.visibility<>'shared' AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))) ORDER BY categories.id`,
		p.visibleArgs(),
		func(rows *sql.Rows) (any, error) {
			var c models.Category
			err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt)
			return c, err
		}); err != nil {
		return err
	}

	// Locations: parent redaction needs the visible-ID set (IDs
	// only, not whole rows) before streaming.
	lfrag, lfragArgs := p.visibleLocationSQL("locations")
	visibleLoc := map[int64]bool{}
	if !p.Admin {
		rows, err := q.QueryContext(ctx, `SELECT locations.id FROM locations
			LEFT JOIN location_visibility lv ON lv.location_id=locations.id
			WHERE `+lfrag, lfragArgs...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			visibleLoc[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if err := section("locations", false,
		`SELECT locations.id,locations.name,locations.parent_id,locations.notes,
		COALESCE(lv.visibility,'shared'),lv.owner_id FROM locations
		LEFT JOIN location_visibility lv ON lv.location_id=locations.id
		WHERE `+lfrag+` ORDER BY locations.id`, lfragArgs,
		func(rows *sql.Rows) (any, error) {
			var loc models.Location
			var parent, owner sql.NullInt64
			if err := rows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes, &loc.Visibility, &owner); err != nil {
				return nil, err
			}
			if parent.Valid && (p.Admin || visibleLoc[parent.Int64]) {
				loc.ParentID = &parent.Int64
			}
			if owner.Valid {
				loc.OwnerID = &owner.Int64
			}
			return loc, nil
		}); err != nil {
		return err
	}

	if err := section("tags", false,
		`SELECT t.id,t.name,COUNT(items.id) FROM tags t
		LEFT JOIN item_tags it ON it.tag_id=t.id
		LEFT JOIN items ON items.id=it.item_id AND `+frag+`
		WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM item_tags it2 WHERE it2.tag_id=t.id)
		OR EXISTS (SELECT 1 FROM item_tags it2 JOIN items ON items.id=it2.item_id
			WHERE it2.tag_id=t.id
			AND NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
				AND v.visibility<>'shared' AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?))))
		GROUP BY t.id ORDER BY t.id`,
		append(append([]any{}, fragArgs...), p.visibleArgs()...),
		func(rows *sql.Rows) (any, error) {
			var t models.Tag
			err := rows.Scan(&t.ID, &t.Name, &t.Count)
			return t, err
		}); err != nil {
		return err
	}

	if err := section("loans", false,
		`SELECT loans.id,loans.item_id,items.title,loans.borrower,
		loans.loaned_at,loans.due_at,loans.returned_at,loans.notes
		FROM loans JOIN items ON items.id=loans.item_id WHERE `+frag+` ORDER BY loans.id`, fragArgs,
		func(rows *sql.Rows) (any, error) {
			var ln models.Loan
			var due, ret sql.NullString
			if err := rows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
				return nil, err
			}
			if due.Valid {
				ln.DueAt = &due.String
			}
			if ret.Valid {
				ln.ReturnedAt = &ret.String
			}
			return ln, nil
		}); err != nil {
		return err
	}

	if err := section("photos", false,
		`SELECT photos.id,photos.item_id,photos.filename,photos.mime,photos.size,photos.created_at
		FROM photos JOIN items ON items.id=photos.item_id WHERE `+frag+` ORDER BY photos.id`, fragArgs,
		func(rows *sql.Rows) (any, error) {
			var ph models.Photo
			err := rows.Scan(&ph.ID, &ph.ItemID, &ph.Filename, &ph.Mime, &ph.Size, &ph.CreatedAt)
			return ph, err
		}); err != nil {
		return err
	}

	if err := raw(`},"changes":[],"tombstones":[]}` + "\n"); err != nil {
		return err
	}
	flush()
	return nil
}

// PruneSyncChanges bounds the change log: rows older than keepFor or
// beyond the newest maxRows are deleted and the floor cursor is
// recorded, so a client presenting an older cursor gets a snapshot
// reset instead of missing tombstones. Called by the backup
// scheduler; safe to call any time.
func (s *Server) PruneSyncChanges(ctx context.Context, keepFor time.Duration, maxRows int) (int64, error) {
	if maxRows < 1000 {
		maxRows = 1000
	}
	cutoff := time.Now().UTC().Add(-keepFor).Format(time.RFC3339)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var floor int64
	// Floor = highest seq that is about to be deleted.
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM sync_changes
		WHERE changed_at < ? OR seq <= COALESCE((SELECT MAX(seq) FROM sync_changes),0) - ?`,
		cutoff, maxRows).Scan(&floor)
	if err != nil {
		return 0, err
	}
	if floor == 0 {
		return 0, tx.Commit()
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM sync_changes WHERE seq<=?`, floor)
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('sync_floor_seq',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value
		WHERE CAST(excluded.value AS INTEGER) > CAST(settings.value AS INTEGER)`,
		strconv.FormatInt(floor, 10)); err != nil {
		return 0, err
	}
	return deleted, tx.Commit()
}

type syncRawChange struct {
	seq       int64
	entity    string
	id        int64
	action    string
	changedAt string
}

type syncBatchEntry struct {
	data    any
	visible bool
}

// syncEntityDataBatch loads current snapshots for the coalesced
// upserts in a delta page with one query per entity type (items
// additionally use enrichBatch's three queries), replacing the
// per-change fetchItem/fetchLoan/visibility queries that made a
// 1,000-change page cost ~5,000 queries. Visibility rules match
// syncEntityData exactly; absent/invisible entities are simply not
// marked visible, so the caller emits a tombstone.
func (s *Server) syncEntityDataBatch(ctx context.Context, q querier, p principal, raw []syncRawChange, latest map[string]int) (map[string]syncBatchEntry, error) {
	idsByEntity := map[string][]int64{}
	for i, c := range raw {
		if c.action != "upsert" || latest[c.entity+"/"+strconv.FormatInt(c.id, 10)] != i {
			continue
		}
		idsByEntity[c.entity] = append(idsByEntity[c.entity], c.id)
	}
	out := map[string]syncBatchEntry{}
	idsJSON := func(ids []int64) (string, error) {
		b, err := json.Marshal(ids)
		return string(b), err
	}
	put := func(entity string, id int64, data any, visible bool) {
		out[entity+"/"+strconv.FormatInt(id, 10)] = syncBatchEntry{data: data, visible: visible}
	}

	if ids := idsByEntity["item"]; len(ids) > 0 {
		js, err := idsJSON(ids)
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT `+itemCols+itemFrom+` WHERE items.id IN (SELECT value FROM json_each(?))`, js)
		if err != nil {
			return nil, err
		}
		var items []*models.Item
		for rows.Next() {
			it, err := scanItem(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			items = append(items, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if err := s.enrichBatch(ctx, q, items); err != nil {
			return nil, err
		}
		for _, it := range items {
			put("item", it.ID, it, canSee(p, it.Visibility, it.OwnerID))
		}
	}
	if ids := idsByEntity["category"]; len(ids) > 0 {
		js, err := idsJSON(ids)
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT categories.id,categories.name,categories.icon,categories.color,categories.created_at,
			CASE WHEN (?=1 OR NOT EXISTS (SELECT 1 FROM items WHERE items.category_id=categories.id)
		OR EXISTS (SELECT 1 FROM items WHERE items.category_id=categories.id
			AND NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
				AND v.visibility<>'shared' AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))) THEN 1 ELSE 0 END FROM categories WHERE categories.id IN (SELECT value FROM json_each(?))`,
			append(append([]any{}, p.visibleArgs()...), js)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c models.Category
			var vis int
			if err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt, &vis); err != nil {
				rows.Close()
				return nil, err
			}
			put("category", c.ID, c, vis == 1)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if ids := idsByEntity["location"]; len(ids) > 0 {
		js, err := idsJSON(ids)
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT locations.id,locations.name,locations.parent_id,locations.notes,
			COALESCE(lv.visibility,'shared'),lv.owner_id FROM locations
			LEFT JOIN location_visibility lv ON lv.location_id=locations.id
			WHERE locations.id IN (SELECT value FROM json_each(?))`, js)
		if err != nil {
			return nil, err
		}
		var locs []models.Location
		for rows.Next() {
			var loc models.Location
			var parent, owner sql.NullInt64
			if err := rows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes, &loc.Visibility, &owner); err != nil {
				rows.Close()
				return nil, err
			}
			if parent.Valid {
				loc.ParentID = &parent.Int64
			}
			if owner.Valid {
				loc.OwnerID = &owner.Int64
			}
			locs = append(locs, loc)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// Redact parent ids the principal cannot see (one query).
		if !p.Admin {
			var parentIDs []int64
			seen := map[int64]bool{}
			for _, loc := range locs {
				if loc.ParentID != nil && !seen[*loc.ParentID] {
					seen[*loc.ParentID] = true
					parentIDs = append(parentIDs, *loc.ParentID)
				}
			}
			hidden := map[int64]bool{}
			if len(parentIDs) > 0 {
				pjs, err := idsJSON(parentIDs)
				if err != nil {
					return nil, err
				}
				vrows, err := q.QueryContext(ctx, `SELECT location_id,visibility,owner_id
					FROM location_visibility WHERE location_id IN (SELECT value FROM json_each(?))`, pjs)
				if err != nil {
					return nil, err
				}
				for vrows.Next() {
					var locID int64
					var vis string
					var owner sql.NullInt64
					if err := vrows.Scan(&locID, &vis, &owner); err != nil {
						vrows.Close()
						return nil, err
					}
					var ownerPtr *int64
					if owner.Valid {
						ownerPtr = &owner.Int64
					}
					if !canSee(p, vis, ownerPtr) {
						hidden[locID] = true
					}
				}
				vrows.Close()
				if err := vrows.Err(); err != nil {
					return nil, err
				}
				// A parent that no longer exists is also hidden.
				erows, err := q.QueryContext(ctx, `SELECT id FROM locations WHERE id IN (SELECT value FROM json_each(?))`, pjs)
				if err != nil {
					return nil, err
				}
				exists := map[int64]bool{}
				for erows.Next() {
					var id int64
					if err := erows.Scan(&id); err != nil {
						erows.Close()
						return nil, err
					}
					exists[id] = true
				}
				erows.Close()
				if err := erows.Err(); err != nil {
					return nil, err
				}
				for _, id := range parentIDs {
					if !exists[id] {
						hidden[id] = true
					}
				}
			}
			for i := range locs {
				if locs[i].ParentID != nil && hidden[*locs[i].ParentID] {
					locs[i].ParentID = nil
				}
			}
		}
		for _, loc := range locs {
			put("location", loc.ID, loc, canSee(p, loc.Visibility, loc.OwnerID))
		}
	}
	if ids := idsByEntity["tag"]; len(ids) > 0 {
		js, err := idsJSON(ids)
		if err != nil {
			return nil, err
		}
		frag, fragArgs := p.visibleItemSQL()
		rows, err := q.QueryContext(ctx, `SELECT t.id,t.name,COUNT(items.id),
			CASE WHEN (?=1 OR NOT EXISTS (SELECT 1 FROM item_tags it2 WHERE it2.tag_id=t.id)
		OR EXISTS (SELECT 1 FROM item_tags it2 JOIN items ON items.id=it2.item_id
			WHERE it2.tag_id=t.id
			AND NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
				AND v.visibility<>'shared' AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))) THEN 1 ELSE 0 END FROM tags t
			LEFT JOIN item_tags it ON it.tag_id=t.id
			LEFT JOIN items ON items.id=it.item_id AND `+frag+`
			WHERE t.id IN (SELECT value FROM json_each(?)) GROUP BY t.id`,
			append(append(append([]any{}, p.visibleArgs()...), fragArgs...), js)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tg models.Tag
			var vis int
			if err := rows.Scan(&tg.ID, &tg.Name, &tg.Count, &vis); err != nil {
				rows.Close()
				return nil, err
			}
			put("tag", tg.ID, tg, vis == 1)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if ids := idsByEntity["loan"]; len(ids) > 0 {
		js, err := idsJSON(ids)
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT loans.id,loans.item_id,items.title,loans.borrower,
			loans.loaned_at,loans.due_at,loans.returned_at,loans.notes,
			COALESCE(iv.visibility,'shared'),iv.owner_id
			FROM loans JOIN items ON items.id=loans.item_id
			LEFT JOIN item_visibility iv ON iv.item_id=items.id
			WHERE loans.id IN (SELECT value FROM json_each(?))`, js)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ln models.Loan
			var due, ret sql.NullString
			var vis string
			var owner sql.NullInt64
			if err := rows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes, &vis, &owner); err != nil {
				rows.Close()
				return nil, err
			}
			if due.Valid {
				ln.DueAt = &due.String
			}
			if ret.Valid {
				ln.ReturnedAt = &ret.String
			}
			var ownerPtr *int64
			if owner.Valid {
				ownerPtr = &owner.Int64
			}
			put("loan", ln.ID, ln, canSee(p, vis, ownerPtr))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if ids := idsByEntity["photo"]; len(ids) > 0 {
		js, err := idsJSON(ids)
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, `SELECT photos.id,photos.item_id,photos.filename,photos.mime,photos.size,photos.created_at,
			COALESCE(iv.visibility,'shared'),iv.owner_id
			FROM photos JOIN items ON items.id=photos.item_id
			LEFT JOIN item_visibility iv ON iv.item_id=items.id
			WHERE photos.id IN (SELECT value FROM json_each(?))`, js)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ph models.Photo
			var vis string
			var owner sql.NullInt64
			if err := rows.Scan(&ph.ID, &ph.ItemID, &ph.Filename, &ph.Mime, &ph.Size, &ph.CreatedAt, &vis, &owner); err != nil {
				rows.Close()
				return nil, err
			}
			var ownerPtr *int64
			if owner.Valid {
				ownerPtr = &owner.Int64
			}
			put("photo", ph.ID, ph, canSee(p, vis, ownerPtr))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
