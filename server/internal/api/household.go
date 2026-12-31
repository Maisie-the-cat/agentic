// Household multi-user support.
//
// The original single token (settings api_token_hash, or the
// AGENTIC_TOKEN override) is the admin principal: it sees and may
// change everything, manages household users, and is the only
// principal that may export/import. Household users each have their
// own token (only its SHA-256 hash is stored) and a role:
//
//   - member:   read/write shared items and locations, plus their
//     own private items and locations.
//   - readonly: read shared plus their own private data; no writes
//     (crash-report upload excepted, so their app can still report).
//
// Visibility lives in item_visibility/location_visibility; a missing
// row means shared, so all pre-household data stays shared. Private
// data belonging to another member is indistinguishable from absent
// (404 / omitted from lists, stats, sync and the web UI), never 403.
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/Maisie-the-cat/agentic/server/internal/auth"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

// MaxHouseholdUsers caps household accounts. Exported so the
// `agentic user add` CLI enforces the same limit as the API
// instead of bypassing it.
const MaxHouseholdUsers = 1000

type principal struct {
	ID    int64 // 0 = admin (legacy/env token)
	Name  string
	Role  string // "admin", "member" or "readonly"
	Admin bool
}

type principalCtxKey struct{}

func withPrincipal(ctx context.Context, p principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// principalFrom returns the authenticated principal. Handlers only
// run behind middleware (or web-session auth), both of which set it;
// the zero value is a non-admin member with id 0, which can see
// shared data only, so a missing principal fails closed.
func principalFrom(ctx context.Context) principal {
	if p, ok := ctx.Value(principalCtxKey{}).(principal); ok {
		return p
	}
	return principal{Role: "member"}
}

func (p principal) canWrite() bool { return p.Admin || p.Role == "member" }

// visibleItemSQL is a WHERE fragment (items aliased as items) that
// admits shared items, the principal's own items, and everything for
// admin. It binds one parameter (the principal id) unless admin.
func (p principal) visibleItemSQL() (string, []any) {
	if p.Admin {
		return "1=1", nil
	}
	return `(NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id)
		OR EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
			AND (v.visibility='shared' OR (v.visibility='private' AND v.owner_id=?))))`, []any{p.ID}
}

// visibleArgs binds (adminFlag, principalID) for literal
// visibility predicates inlined at call sites.
func (p principal) visibleArgs() []any {
	admin := 0
	if p.Admin {
		admin = 1
	}
	return []any{admin, p.ID}
}

func (p principal) visibleLocationSQL(alias string) (string, []any) {
	if p.Admin {
		return "1=1", nil
	}
	// alias is a fixed internal identifier, never user input.
	return `(NOT EXISTS (SELECT 1 FROM location_visibility v WHERE v.location_id=` + alias + `.id)
		OR EXISTS (SELECT 1 FROM location_visibility v WHERE v.location_id=` + alias + `.id
			AND (v.visibility='shared' OR (v.visibility='private' AND v.owner_id=?))))`, []any{p.ID}
}

// itemVisibility returns (visibility, ownerID, exists, error).
func itemVisibility(ctx context.Context, q querier, itemID int64) (string, *int64, bool, error) {
	var vis string
	var owner sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT visibility, owner_id FROM item_visibility WHERE item_id=?`, itemID).Scan(&vis, &owner)
	if err == sql.ErrNoRows {
		return "shared", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	if owner.Valid {
		return vis, &owner.Int64, true, nil
	}
	return vis, nil, true, nil
}

func locationVisibility(ctx context.Context, q querier, locationID int64) (string, *int64, bool, error) {
	var vis string
	var owner sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT visibility, owner_id FROM location_visibility WHERE location_id=?`, locationID).Scan(&vis, &owner)
	if err == sql.ErrNoRows {
		return "shared", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	if owner.Valid {
		return vis, &owner.Int64, true, nil
	}
	return vis, nil, true, nil
}

func canSee(p principal, visibility string, ownerID *int64) bool {
	if p.Admin || visibility == "shared" {
		return true
	}
	// "private" is owner-only; any other stored value (corrupt or
	// crafted restore) fails closed instead of reading as shared.
	return visibility == "private" && ownerID != nil && *ownerID == p.ID && p.ID != 0
}

// itemVisibleTo reports whether the item exists and is visible.
// A private item of another member reports false, like a missing one.
func itemVisibleTo(ctx context.Context, q querier, p principal, itemID int64) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE id=?`, itemID).Scan(&n); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	vis, owner, _, err := itemVisibility(ctx, q, itemID)
	if err != nil {
		return false, err
	}
	return canSee(p, vis, owner), nil
}

func locationVisibleTo(ctx context.Context, q querier, p principal, locationID int64) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM locations WHERE id=?`, locationID).Scan(&n); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	vis, owner, _, err := locationVisibility(ctx, q, locationID)
	if err != nil {
		return false, err
	}
	return canSee(p, vis, owner), nil
}

// resolveVisibility validates a requested visibility/owner change.
// curVis/curOwner are the stored values; wantVis/wantOwner are the
// optional request fields (nil = unchanged). It returns the values
// to store, or an error message for a 400/403 (forbidden flag).
func resolveVisibility(p principal, curVis string, curOwner *int64, wantVis *string, wantOwner *int64, creating bool) (string, *int64, string, bool) {
	vis, owner := curVis, curOwner
	if vis != "shared" && vis != "private" {
		vis = "private" // unknown stored value fails closed
	}
	if creating {
		vis = "shared"
		if p.ID != 0 {
			id := p.ID
			owner = &id
		} else {
			owner = nil
		}
	}
	changed := false
	if wantVis != nil {
		v := strings.ToLower(strings.TrimSpace(*wantVis))
		if v != "shared" && v != "private" {
			return "", nil, "visibility must be shared or private", false
		}
		if v != vis {
			changed = true
		}
		vis = v
	}
	if wantOwner != nil {
		if *wantOwner <= 0 {
			return "", nil, "owner_id must be a positive integer", false
		}
		if owner == nil || *owner != *wantOwner {
			changed = true
		}
		owner = wantOwner
	}
	if changed && !p.Admin {
		// Members may set visibility/owner only on their own data:
		// on create that means themselves; on update the current
		// owner must be them (a shared item owned by someone else
		// cannot be made private — or reassigned — by a member).
		if creating {
			if owner == nil || *owner != p.ID {
				return "", nil, "members may only create items/locations owned by themselves", true
			}
		} else if curOwner == nil || *curOwner != p.ID {
			return "", nil, "only the owner or the admin may change visibility or owner", true
		}
		if owner == nil || *owner != p.ID {
			return "", nil, "members may not assign ownership to another user", true
		}
	}
	if vis == "private" && owner == nil && !p.Admin {
		id := p.ID
		owner = &id
	}
	return vis, owner, "", false
}

func setItemVisibility(ctx context.Context, tx *sql.Tx, itemID int64, vis string, owner *int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO item_visibility(item_id,owner_id,visibility) VALUES(?,?,?)
		 ON CONFLICT(item_id) DO UPDATE SET owner_id=excluded.owner_id, visibility=excluded.visibility
		 WHERE item_visibility.visibility IS NOT excluded.visibility
		    OR item_visibility.owner_id IS NOT excluded.owner_id`,
		itemID, nullableInt(owner), vis)
	return err
}

func setLocationVisibility(ctx context.Context, tx *sql.Tx, locationID int64, vis string, owner *int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO location_visibility(location_id,owner_id,visibility) VALUES(?,?,?)
		 ON CONFLICT(location_id) DO UPDATE SET owner_id=excluded.owner_id, visibility=excluded.visibility
		 WHERE location_visibility.visibility IS NOT excluded.visibility
		    OR location_visibility.owner_id IS NOT excluded.owner_id`,
		locationID, nullableInt(owner), vis)
	return err
}

func ownerExists(ctx context.Context, q querier, owner *int64) (bool, error) {
	if owner == nil {
		return true, nil
	}
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM household_users WHERE id=? AND revoked_at=''`, *owner).Scan(&n)
	return n > 0, err
}

// authenticate resolves a bearer token to a principal. The admin
// token (env override first, then stored hash) wins; otherwise a
// non-revoked household user's token hash is looked up. Household
// tokens keep working when AGENTIC_TOKEN is set: the env var
// overrides only the admin token, as before.
func (s *Server) authenticate(r *http.Request) (principal, bool, error) {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "Bearer ") {
		return principal{}, false, nil
	}
	token := strings.TrimSpace(h[7:])
	if token == "" || strings.ContainsAny(token, " \t") {
		return principal{}, false, nil
	}
	return s.authenticateToken(r.Context(), token)
}

func (s *Server) authenticateToken(ctx context.Context, token string) (principal, bool, error) {
	if s.EnvToken != "" {
		if auth.Verify(token, auth.Hash(s.EnvToken)) {
			return principal{Name: "admin", Role: "admin", Admin: true}, true, nil
		}
	} else {
		hash, err := db.GetSettingContext(ctx, s.DB, db.TokenHashKey)
		if err != nil {
			return principal{}, false, err
		}
		if hash != "" && auth.Verify(token, hash) {
			return principal{Name: "admin", Role: "admin", Admin: true}, true, nil
		}
	}
	var p principal
	err := s.DB.QueryRowContext(ctx,
		`SELECT id,name,role FROM household_users WHERE token_hash=? AND revoked_at=''`,
		auth.Hash(token)).Scan(&p.ID, &p.Name, &p.Role)
	if err == sql.ErrNoRows {
		return principal{}, false, nil
	}
	if err != nil {
		// A database that predates household_users (restored, not yet
		// served) has no household tokens; treat as no match rather
		// than failing admin auth. Open() recreates the table, so
		// this only matters for hand-built Server values in tests.
		if strings.Contains(err.Error(), "no such table") {
			return principal{}, false, nil
		}
		return principal{}, false, err
	}
	if p.Role != "member" && p.Role != "readonly" {
		return principal{}, false, nil // unknown stored role: no access
	}
	return p, true, nil
}

func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if principalFrom(r.Context()).Admin {
		return true
	}
	writeErr(w, http.StatusForbidden, "forbidden", "this operation requires the admin token")
	return false
}

// --- household user management (admin only) ---

type householdUser struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at"`
	RevokedAt string `json:"revoked_at,omitempty"`
}

type householdUserInput struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

func validateHouseholdInput(in *householdUserInput) string {
	in.Name = strings.TrimSpace(in.Name)
	in.Role = strings.ToLower(strings.TrimSpace(in.Role))
	if in.Name == "" {
		return "name is required"
	}
	if msg := checkLen("name", in.Name, 100); msg != "" {
		return msg
	}
	if in.Role == "" {
		in.Role = "member"
	}
	if in.Role != "member" && in.Role != "readonly" {
		return "role must be member or readonly"
	}
	return ""
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	writeJSON(w, 200, map[string]any{
		"id": p.ID, "name": p.Name, "role": p.Role, "is_admin": p.Admin,
	})
}

func (s *Server) listHouseholdUsers(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(),
		`SELECT id,name,role,created_at,revoked_at FROM household_users ORDER BY name_fold LIMIT 1001`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []householdUser{}
	for rows.Next() {
		var u householdUser
		if err := rows.Scan(&u.ID, &u.Name, &u.Role, &u.CreatedAt, &u.RevokedAt); err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	truncated := len(out) > 1000
	if truncated {
		out = out[:1000]
		w.Header().Set("X-Agentic-Truncated", "true")
	}
	writeJSON(w, 200, map[string]any{"users": out, "truncated": truncated})
}

func (s *Server) createHouseholdUser(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in householdUserInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateHouseholdInput(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	token, err := auth.Generate()
	if err != nil {
		s.fail(w, err)
		return
	}
	// Count-and-insert in one immediate transaction: checking the
	// quota outside it let concurrent creates race past the cap.
	// The token is only returned after a successful commit.
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var userCount int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM (SELECT 1 FROM household_users LIMIT ?)`, MaxHouseholdUsers).Scan(&userCount); err != nil {
		s.fail(w, err)
		return
	}
	if userCount >= MaxHouseholdUsers {
		writeErr(w, http.StatusInsufficientStorage, "quota_exceeded", "household user limit reached")
		return
	}
	ts := now()
	res, err := tx.ExecContext(r.Context(),
		`INSERT INTO household_users(name,name_fold,token_hash,role,created_at) VALUES(?,?,?,?,?)`,
		in.Name, db.FoldName(in.Name), auth.Hash(token), in.Role, ts)
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "a household user with that name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	// The token is returned exactly once; only its hash is stored.
	writeJSON(w, 201, map[string]any{
		"id": id, "name": in.Name, "role": in.Role, "created_at": ts, "token": token,
	})
}

func (s *Server) updateHouseholdUser(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in struct {
		Name    *string `json:"name,omitempty"`
		Role    *string `json:"role,omitempty"`
		Revoked *bool   `json:"revoked,omitempty"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	// Partial update: omitted fields keep their current values.
	// In particular omitting "revoked" must not un-revoke (and
	// resurrect the old token), and omitting "role" must not
	// promote a readonly user to member.
	var cur householdUser
	err := s.DB.QueryRowContext(r.Context(),
		`SELECT id,name,role,created_at,revoked_at FROM household_users WHERE id=?`, id).
		Scan(&cur.ID, &cur.Name, &cur.Role, &cur.CreatedAt, &cur.RevokedAt)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	hi := householdUserInput{Name: cur.Name, Role: cur.Role}
	if in.Name != nil {
		hi.Name = *in.Name
	}
	if in.Role != nil {
		hi.Role = *in.Role
	}
	if msg := validateHouseholdInput(&hi); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	revokedAt := cur.RevokedAt
	if in.Revoked != nil {
		if *in.Revoked {
			if revokedAt == "" {
				revokedAt = now()
			}
		} else {
			revokedAt = ""
		}
	}
	res, err := s.DB.ExecContext(r.Context(),
		`UPDATE household_users SET name=?,name_fold=?,role=?,revoked_at=? WHERE id=?`,
		hi.Name, db.FoldName(hi.Name), hi.Role, revokedAt, id)
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "a household user with that name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if revokedAt != "" {
		_, _ = s.DB.ExecContext(r.Context(), `DELETE FROM web_sessions WHERE user_id=?`, id)
	}
	var u householdUser
	err = s.DB.QueryRowContext(r.Context(),
		`SELECT id,name,role,created_at,revoked_at FROM household_users WHERE id=?`, id).
		Scan(&u.ID, &u.Name, &u.Role, &u.CreatedAt, &u.RevokedAt)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, u)
}

func (s *Server) rotateHouseholdToken(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	token, err := auth.Generate()
	if err != nil {
		s.fail(w, err)
		return
	}
	res, err := s.DB.ExecContext(r.Context(),
		`UPDATE household_users SET token_hash=?, revoked_at='' WHERE id=?`, auth.Hash(token), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	_, _ = s.DB.ExecContext(r.Context(), `DELETE FROM web_sessions WHERE user_id=?`, id)
	writeJSON(w, 200, map[string]any{"id": id, "token": token})
}

// deleteHouseholdUser removes the user. Their private items and
// locations become admin-only private (owner cleared) rather than
// silently becoming shared; shared data stays shared. Web sessions
// are dropped. This is deliberate: deleting a person must not
// publish their private inventory to the household.
func (s *Server) deleteHouseholdUser(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	// Touch affected items first so their ETag (updated_at) moves
	// when ownership is cleared below.
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE items SET updated_at=CASE WHEN updated_at >= ? THEN strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second') ELSE ? END
		 WHERE id IN (SELECT item_id FROM item_visibility WHERE owner_id=?)`,
		now(), now(), id); err != nil {
		s.fail(w, err)
		return
	}
	for _, stmt := range []string{
		`UPDATE item_visibility SET owner_id=NULL WHERE owner_id=?`,
		`UPDATE location_visibility SET owner_id=NULL WHERE owner_id=?`,
		`DELETE FROM web_sessions WHERE user_id=?`,
	} {
		if _, err := tx.ExecContext(r.Context(), stmt, id); err != nil {
			s.fail(w, err)
			return
		}
	}
	res, err := tx.ExecContext(r.Context(), `DELETE FROM household_users WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
