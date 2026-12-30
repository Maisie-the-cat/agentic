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
	floor, _ = strconv.ParseInt(floorStr, 10, 64)
	return maxSeq, floor, nil
}

func (s *Server) syncChanges(w http.ResponseWriter, r *http.Request) {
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
	err := s.readSnapshot(ctx, func(q querier) error {
		maxSeq, floor, err := s.syncHead(ctx, q)
		if err != nil {
			return err
		}
		etag = fmt.Sprintf(`"sync-%d-%d"`, p.ID, maxSeq)
		if sinceRaw != "" && since == maxSeq && maxSeq > 0 {
			if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag || match == "*" {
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
			snap, err := s.syncSnapshot(ctx, q, p)
			if err != nil {
				return err
			}
			resp = map[string]any{
				"mode": "snapshot", "reset_required": sinceRaw != "" && since != 0,
				"cursor": encodeCursor(maxSeq), "next_cursor": encodeCursor(maxSeq),
				"has_more": false, "snapshot": snap,
				"changes": []syncChange{}, "tombstones": []syncTombstone{},
			}
			return nil
		}
		rows, err := q.QueryContext(ctx,
			`SELECT seq,entity,entity_id,action,changed_at FROM sync_changes
			 WHERE seq>? ORDER BY seq LIMIT ?`, since, limit+1)
		if err != nil {
			return err
		}
		type rawChange struct {
			seq       int64
			entity    string
			id        int64
			action    string
			changedAt string
		}
		var raw []rawChange
		for rows.Next() {
			var c rawChange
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
		changes := []syncChange{}
		tombstones := []syncTombstone{}
		for i, c := range raw {
			if latest[c.entity+"/"+strconv.FormatInt(c.id, 10)] != i {
				continue
			}
			ch := syncChange{Seq: c.seq, Entity: c.entity, ID: c.id, Action: c.action, ChangedAt: c.changedAt}
			if c.action == "upsert" {
				data, visible, err := s.syncEntityData(ctx, q, p, c.entity, c.id)
				if err != nil {
					return err
				}
				if visible {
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
			"mode": "delta", "reset_required": false,
			"cursor": encodeCursor(since), "next_cursor": encodeCursor(nextSeq),
			"has_more": hasMore, "changes": changes, "tombstones": tombstones,
		}
		return nil
	})
	if err != nil {
		s.fail(w, err)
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

// syncEntityData returns the current visible snapshot of one entity.
func (s *Server) syncEntityData(ctx context.Context, q querier, p principal, entity string, id int64) (any, bool, error) {
	switch entity {
	case "item":
		it, err := s.fetchItem(ctx, q, id)
		if err == errNotFound {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if !canSee(p, it.Visibility, it.OwnerID) {
			return nil, false, nil
		}
		return it, true, nil
	case "category":
		var c models.Category
		err := q.QueryRowContext(ctx, `SELECT id,name,icon,color,created_at FROM categories WHERE id=?`, id).
			Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt)
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		return c, err == nil, err
	case "location":
		loc, visible, err := fetchLocation(ctx, q, p, id)
		return loc, visible, err
	case "tag":
		frag, fragArgs := p.visibleItemSQL()
		var t models.Tag
		err := q.QueryRowContext(ctx, `SELECT t.id,t.name,COUNT(items.id) FROM tags t
			LEFT JOIN item_tags it ON it.tag_id=t.id
			LEFT JOIN items ON items.id=it.item_id AND `+frag+`
			WHERE t.id=? GROUP BY t.id`, append(fragArgs, id)...).Scan(&t.ID, &t.Name, &t.Count)
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		return t, err == nil, err
	case "loan":
		ln, err := s.fetchLoan(ctx, q, id)
		if err == errNotFound {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		visible, err := itemVisibleTo(ctx, q, p, ln.ItemID)
		return ln, visible, err
	case "photo":
		var ph models.Photo
		err := q.QueryRowContext(ctx, `SELECT id,item_id,filename,mime,size,created_at FROM photos WHERE id=?`, id).
			Scan(&ph.ID, &ph.ItemID, &ph.Filename, &ph.Mime, &ph.Size, &ph.CreatedAt)
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		visible, err := itemVisibleTo(ctx, q, p, ph.ItemID)
		return ph, visible, err
	}
	return nil, false, nil
}

func fetchLocation(ctx context.Context, q querier, p principal, id int64) (models.Location, bool, error) {
	var loc models.Location
	var parent, owner sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT locations.id,locations.name,locations.parent_id,locations.notes,
		COALESCE(lv.visibility,'shared'),lv.owner_id FROM locations
		LEFT JOIN location_visibility lv ON lv.location_id=locations.id
		WHERE locations.id=?`, id).Scan(&loc.ID, &loc.Name, &parent, &loc.Notes, &loc.Visibility, &owner)
	if err == sql.ErrNoRows {
		return loc, false, nil
	}
	if err != nil {
		return loc, false, err
	}
	if parent.Valid {
		loc.ParentID = &parent.Int64
	}
	if owner.Valid {
		loc.OwnerID = &owner.Int64
	}
	if !canSee(p, loc.Visibility, loc.OwnerID) {
		return loc, false, nil
	}
	if loc.ParentID != nil && !p.Admin {
		if visible, err := locationVisibleTo(ctx, q, p, *loc.ParentID); err != nil {
			return loc, false, err
		} else if !visible {
			loc.ParentID = nil
		}
	}
	return loc, true, nil
}

func (s *Server) syncSnapshot(ctx context.Context, q querier, p principal) (map[string]any, error) {
	frag, fragArgs := p.visibleItemSQL()
	items := []*models.Item{}
	rows, err := q.QueryContext(ctx, `SELECT `+itemCols+itemFrom+` WHERE `+frag+` ORDER BY items.id`, fragArgs...)
	if err != nil {
		return nil, err
	}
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

	categories := []models.Category{}
	crows, err := q.QueryContext(ctx, `SELECT id,name,icon,color,created_at FROM categories ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for crows.Next() {
		var c models.Category
		if err := crows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt); err != nil {
			crows.Close()
			return nil, err
		}
		categories = append(categories, c)
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return nil, err
	}

	lfrag, lfragArgs := p.visibleLocationSQL("locations")
	locations := []models.Location{}
	lrows, err := q.QueryContext(ctx, `SELECT locations.id,locations.name,locations.parent_id,locations.notes,
		COALESCE(lv.visibility,'shared'),lv.owner_id FROM locations
		LEFT JOIN location_visibility lv ON lv.location_id=locations.id
		WHERE `+lfrag+` ORDER BY locations.id`, lfragArgs...)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var loc models.Location
		var parent, owner sql.NullInt64
		if err := lrows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes, &loc.Visibility, &owner); err != nil {
			lrows.Close()
			return nil, err
		}
		if parent.Valid {
			loc.ParentID = &parent.Int64
		}
		if owner.Valid {
			loc.OwnerID = &owner.Int64
		}
		locations = append(locations, loc)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}
	if !p.Admin {
		visibleIDs := map[int64]bool{}
		for _, loc := range locations {
			visibleIDs[loc.ID] = true
		}
		for i := range locations {
			if locations[i].ParentID != nil && !visibleIDs[*locations[i].ParentID] {
				locations[i].ParentID = nil
			}
		}
	}

	tags := []models.Tag{}
	trows, err := q.QueryContext(ctx, `SELECT t.id,t.name,COUNT(items.id) FROM tags t
		LEFT JOIN item_tags it ON it.tag_id=t.id
		LEFT JOIN items ON items.id=it.item_id AND `+frag+`
		GROUP BY t.id ORDER BY t.id`, fragArgs...)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var t models.Tag
		if err := trows.Scan(&t.ID, &t.Name, &t.Count); err != nil {
			trows.Close()
			return nil, err
		}
		tags = append(tags, t)
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return nil, err
	}

	loans := []models.Loan{}
	loanRows, err := q.QueryContext(ctx, `SELECT loans.id,loans.item_id,items.title,loans.borrower,
		loans.loaned_at,loans.due_at,loans.returned_at,loans.notes
		FROM loans JOIN items ON items.id=loans.item_id WHERE `+frag+` ORDER BY loans.id`, fragArgs...)
	if err != nil {
		return nil, err
	}
	for loanRows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := loanRows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			loanRows.Close()
			return nil, err
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		loans = append(loans, ln)
	}
	loanRows.Close()
	if err := loanRows.Err(); err != nil {
		return nil, err
	}

	photos := []models.Photo{}
	prows, err := q.QueryContext(ctx, `SELECT photos.id,photos.item_id,photos.filename,photos.mime,photos.size,photos.created_at
		FROM photos JOIN items ON items.id=photos.item_id WHERE `+frag+` ORDER BY photos.id`, fragArgs...)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var ph models.Photo
		if err := prows.Scan(&ph.ID, &ph.ItemID, &ph.Filename, &ph.Mime, &ph.Size, &ph.CreatedAt); err != nil {
			prows.Close()
			return nil, err
		}
		photos = append(photos, ph)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return nil, err
	}

	return map[string]any{
		"items": items, "categories": categories, "locations": locations,
		"tags": tags, "loans": loans, "photos": photos,
	}, nil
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
