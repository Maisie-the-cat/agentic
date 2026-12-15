// Package api implements the /api/v1 HTTP API.
package api

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/auth"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

const (
	maxJSONBytes  = 1 << 20
	maxPhotoBytes = 10 << 20
)

var errNotFound = errors.New("not found")

type Server struct {
	DB       *sql.DB
	DataDir  string
	Version  string
	EnvToken string // AGENTIC_TOKEN; if set it overrides the stored hash
	Log      *slog.Logger
}

func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Handler returns the full HTTP handler (auth + security headers + logging).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/items", s.listItems)
	mux.HandleFunc("POST /api/v1/items", s.createItem)
	mux.HandleFunc("GET /api/v1/items/{id}", s.getItemHandler)
	mux.HandleFunc("PUT /api/v1/items/{id}", s.updateItem)
	mux.HandleFunc("DELETE /api/v1/items/{id}", s.deleteItem)
	mux.HandleFunc("POST /api/v1/items/{id}/photos", s.uploadPhoto)
	mux.HandleFunc("POST /api/v1/items/{id}/loan", s.createLoan)
	mux.HandleFunc("GET /api/v1/photos/{id}", s.servePhoto)
	mux.HandleFunc("DELETE /api/v1/photos/{id}", s.deletePhoto)
	mux.HandleFunc("GET /api/v1/categories", s.listCategories)
	mux.HandleFunc("POST /api/v1/categories", s.createCategory)
	mux.HandleFunc("PUT /api/v1/categories/{id}", s.updateCategory)
	mux.HandleFunc("DELETE /api/v1/categories/{id}", s.deleteCategory)
	mux.HandleFunc("GET /api/v1/locations", s.listLocations)
	mux.HandleFunc("POST /api/v1/locations", s.createLocation)
	mux.HandleFunc("PUT /api/v1/locations/{id}", s.updateLocation)
	mux.HandleFunc("DELETE /api/v1/locations/{id}", s.deleteLocation)
	mux.HandleFunc("GET /api/v1/tags", s.listTags)
	mux.HandleFunc("POST /api/v1/tags", s.createTag)
	mux.HandleFunc("DELETE /api/v1/tags/{id}", s.deleteTag)
	mux.HandleFunc("GET /api/v1/loans", s.listLoans)
	mux.HandleFunc("POST /api/v1/loans/{id}/return", s.returnLoan)
	mux.HandleFunc("GET /api/v1/stats", s.stats)
	mux.HandleFunc("GET /api/v1/export", s.export)
	mux.HandleFunc("POST /api/v1/import", s.importData)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "no such route")
	})
	return s.middleware(mux)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		// No CORS headers: the intended client is native, not a browser.
		start := time.Now()
		if r.URL.Path != "/api/v1/health" {
			if !s.authorized(r) {
				writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
				s.logger().Info("request", "method", r.Method, "path", r.URL.Path, "status", 401)
				return
			}
		}
		next.ServeHTTP(w, r)
		s.logger().Info("request", "method", r.Method, "path", r.URL.Path, "dur_ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || token == "" {
		return false
	}
	if s.EnvToken != "" {
		return auth.Verify(token, auth.Hash(s.EnvToken))
	}
	hash, err := db.GetSetting(s.DB, db.TokenHashKey)
	if err != nil || hash == "" {
		return false
	}
	return auth.Verify(token, hash)
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	s.logger().Error("internal error", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func validDate(s string) bool {
	if s == "" {
		return true
	}
	if _, err := time.Parse("2006-01-02", s); err == nil {
		return true
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

func checkLen(field, v string, max int) string {
	if len([]rune(v)) > max {
		return fmt.Sprintf("%s must be at most %d characters", field, max)
	}
	return ""
}

// validateItem returns an error message, or "".
func validateItem(in *models.ItemInput) string {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return "title is required"
	}
	for _, c := range []struct {
		f, v string
		max  int
	}{
		{"title", in.Title, 500}, {"creator", in.Creator, 500},
		{"format", in.Format, 200}, {"platform", in.Platform, 200},
		{"condition", in.Condition, 200}, {"barcode", in.Barcode, 100},
		{"isbn", in.ISBN, 100}, {"purchase_source", in.PurchaseSource, 500},
		{"notes", in.Notes, 10000},
	} {
		if msg := checkLen(c.f, c.v, c.max); msg != "" {
			return msg
		}
	}
	if in.Rating != nil && (*in.Rating < 0 || *in.Rating > 5) {
		return "rating must be between 0 and 5"
	}
	if in.PurchasePriceCents != nil && *in.PurchasePriceCents < 0 {
		return "purchase_price_cents must be >= 0"
	}
	if !validDate(in.PurchaseDate) {
		return "purchase_date must be YYYY-MM-DD or RFC3339"
	}
	if len(in.Tags) > 50 {
		return "at most 50 tags"
	}
	for _, t := range in.Tags {
		if strings.TrimSpace(t) == "" || len([]rune(t)) > 100 {
			return "each tag must be 1-100 characters"
		}
	}
	return ""
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
}

// --- items ---

const itemCols = `items.id, items.title, items.creator, items.category_id,
	COALESCE(c.name,''), items.format, items.platform, items.condition,
	items.location_id, COALESCE(l.name,''), items.barcode, items.isbn,
	items.purchase_price_cents, items.purchase_date, items.purchase_source,
	items.notes, items.rating, items.created_at, items.updated_at`

const itemFrom = ` FROM items
	LEFT JOIN categories c ON c.id = items.category_id
	LEFT JOIN locations l ON l.id = items.location_id`

func scanItem(row interface{ Scan(...any) error }) (*models.Item, error) {
	var it models.Item
	var catID, locID, price sql.NullInt64
	var rating sql.NullInt64
	err := row.Scan(&it.ID, &it.Title, &it.Creator, &catID, &it.CategoryName,
		&it.Format, &it.Platform, &it.Condition, &locID, &it.LocationName,
		&it.Barcode, &it.ISBN, &price, &it.PurchaseDate, &it.PurchaseSource,
		&it.Notes, &rating, &it.CreatedAt, &it.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if catID.Valid {
		it.CategoryID = &catID.Int64
	}
	if locID.Valid {
		it.LocationID = &locID.Int64
	}
	if price.Valid {
		it.PurchasePriceCents = &price.Int64
	}
	if rating.Valid {
		v := int(rating.Int64)
		it.Rating = &v
	}
	it.Tags = []string{}
	it.PhotoIDs = []int64{}
	return &it, nil
}

// enrich fills tags, photo_ids and active_loan for one item.
func (s *Server) enrich(it *models.Item) error {
	rows, err := s.DB.Query(`SELECT t.name FROM tags t JOIN item_tags it ON it.tag_id=t.id
		WHERE it.item_id=? ORDER BY t.name COLLATE NOCASE`, it.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		it.Tags = append(it.Tags, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	prows, err := s.DB.Query(`SELECT id FROM photos WHERE item_id=? ORDER BY id`, it.ID)
	if err != nil {
		return err
	}
	for prows.Next() {
		var id int64
		if err := prows.Scan(&id); err != nil {
			prows.Close()
			return err
		}
		it.PhotoIDs = append(it.PhotoIDs, id)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return err
	}
	loan, err := s.activeLoan(it.ID)
	if err != nil {
		return err
	}
	it.ActiveLoan = loan
	return nil
}

func (s *Server) activeLoan(itemID int64) (*models.Loan, error) {
	var ln models.Loan
	var due, ret sql.NullString
	err := s.DB.QueryRow(`SELECT id,item_id,borrower,loaned_at,due_at,returned_at,notes
		FROM loans WHERE item_id=? AND returned_at IS NULL ORDER BY id DESC LIMIT 1`, itemID).
		Scan(&ln.ID, &ln.ItemID, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if due.Valid {
		ln.DueAt = &due.String
	}
	if ret.Valid {
		ln.ReturnedAt = &ret.String
	}
	return &ln, nil
}

func (s *Server) fetchItem(id int64) (*models.Item, error) {
	it, err := scanItem(s.DB.QueryRow(`SELECT `+itemCols+itemFrom+` WHERE items.id=?`, id))
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.enrich(it); err != nil {
		return nil, err
	}
	return it, nil
}

// ftsQuery turns free text into a safe FTS5 prefix query: each term quoted.
func ftsQuery(q string) string {
	terms := strings.Fields(q)
	parts := make([]string, 0, len(terms))
	for _, t := range terms {
		parts = append(parts, `"`+strings.ReplaceAll(t, `"`, `""`)+`"*`)
	}
	return strings.Join(parts, " AND ")
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var where []string
	var args []any
	join := ""
	if v := strings.TrimSpace(q.Get("q")); v != "" {
		join = ` JOIN items_fts ON items_fts.rowid = items.id`
		where = append(where, `items_fts MATCH ?`)
		args = append(args, ftsQuery(v))
	}
	for _, f := range []struct{ param, col string }{
		{"category_id", "items.category_id"}, {"location_id", "items.location_id"},
	} {
		if v := q.Get(f.param); v != "" {
			id, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				writeErr(w, 400, "validation", f.param+" must be an integer")
				return
			}
			where = append(where, f.col+"=?")
			args = append(args, id)
		}
	}
	if v := q.Get("tag"); v != "" {
		where = append(where, `EXISTS (SELECT 1 FROM item_tags it JOIN tags t ON t.id=it.tag_id
			WHERE it.item_id=items.id AND t.name=? COLLATE NOCASE)`)
		args = append(args, v)
	}
	if v := q.Get("loaned"); v != "" {
		switch v {
		case "true":
			where = append(where, `EXISTS (SELECT 1 FROM loans WHERE item_id=items.id AND returned_at IS NULL)`)
		case "false":
			where = append(where, `NOT EXISTS (SELECT 1 FROM loans WHERE item_id=items.id AND returned_at IS NULL)`)
		default:
			writeErr(w, 400, "validation", "loaned must be true or false")
			return
		}
	}
	order := "items.title COLLATE NOCASE ASC, items.id ASC"
	switch q.Get("sort") {
	case "", "title":
	case "created":
		order = "items.created_at DESC, items.id DESC"
	case "updated":
		order = "items.updated_at DESC, items.id DESC"
	default:
		writeErr(w, 400, "validation", "sort must be title, created or updated")
		return
	}
	limit, offset := 50, 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, 400, "validation", "limit must be a positive integer")
			return
		}
		limit = min(n, 500)
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeErr(w, 400, "validation", "offset must be >= 0")
			return
		}
		offset = n
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}
	var total int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items`+join+whereSQL, args...).Scan(&total); err != nil {
		s.fail(w, err)
		return
	}
	rows, err := s.DB.Query(`SELECT `+itemCols+itemFrom+join+whereSQL+
		` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		s.fail(w, err)
		return
	}
	items := []*models.Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			rows.Close()
			s.fail(w, err)
			return
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	for _, it := range items {
		if err := s.enrich(it); err != nil {
			s.fail(w, err)
			return
		}
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total})
}

// checkRefs verifies category/location exist; returns error message or "".
func (s *Server) checkRefs(in *models.ItemInput) (string, error) {
	for _, ref := range []struct {
		id    *int64
		table string
		field string
	}{{in.CategoryID, "categories", "category_id"}, {in.LocationID, "locations", "location_id"}} {
		if ref.id == nil {
			continue
		}
		var n int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM `+ref.table+` WHERE id=?`, *ref.id).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return ref.field + " does not exist", nil
		}
	}
	return "", nil
}

func setTags(tx *sql.Tx, itemID int64, names []string) error {
	if _, err := tx.Exec(`DELETE FROM item_tags WHERE item_id=?`, itemID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, err := tx.Exec(`INSERT INTO tags(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
			return err
		}
		var tagID int64
		if err := tx.QueryRow(`SELECT id FROM tags WHERE name=? COLLATE NOCASE`, name).Scan(&tagID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO item_tags(item_id,tag_id) VALUES(?,?)`, itemID, tagID); err != nil {
			return err
		}
	}
	return nil
}

func nullableInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
func nullableRating(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *Server) createItem(w http.ResponseWriter, r *http.Request) {
	var in models.ItemInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateItem(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	if msg, err := s.checkRefs(&in); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	ts := now()
	res, err := tx.Exec(`INSERT INTO items(title,creator,category_id,format,platform,condition,
		location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Title, in.Creator, nullableInt(in.CategoryID), in.Format, in.Platform, in.Condition,
		nullableInt(in.LocationID), in.Barcode, in.ISBN, nullableInt(in.PurchasePriceCents),
		in.PurchaseDate, in.PurchaseSource, in.Notes, nullableRating(in.Rating), ts, ts)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := setTags(tx, id, in.Tags); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	it, err := s.fetchItem(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, it)
}

func (s *Server) getItemHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	it, err := s.fetchItem(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, it)
}

func (s *Server) updateItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in models.ItemInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateItem(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	if msg, err := s.checkRefs(&in); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE items SET title=?,creator=?,category_id=?,format=?,platform=?,
		condition=?,location_id=?,barcode=?,isbn=?,purchase_price_cents=?,purchase_date=?,
		purchase_source=?,notes=?,rating=?,updated_at=? WHERE id=?`,
		in.Title, in.Creator, nullableInt(in.CategoryID), in.Format, in.Platform, in.Condition,
		nullableInt(in.LocationID), in.Barcode, in.ISBN, nullableInt(in.PurchasePriceCents),
		in.PurchaseDate, in.PurchaseSource, in.Notes, nullableRating(in.Rating), now(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := setTags(tx, id, in.Tags); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	it, err := s.fetchItem(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, it)
}

func (s *Server) deleteItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	rows, err := s.DB.Query(`SELECT filename FROM photos WHERE item_id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var files []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err == nil {
			files = append(files, f)
		}
	}
	rows.Close()
	res, err := s.DB.Exec(`DELETE FROM items WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	for _, f := range files {
		_ = os.Remove(filepath.Join(s.DataDir, "photos", filepath.Base(f)))
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- categories & locations ---

type categoryInput struct {
	Name  string `json:"name"`
	Icon  string `json:"icon"`
	Color string `json:"color"`
}

func validateNameIconColor(in *categoryInput) string {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "name is required"
	}
	if msg := checkLen("name", in.Name, 200); msg != "" {
		return msg
	}
	if msg := checkLen("icon", in.Icon, 100); msg != "" {
		return msg
	}
	return checkLen("color", in.Color, 50)
}

func (s *Server) listCategories(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.Query(`SELECT id,name,icon,color,created_at FROM categories ORDER BY name COLLATE NOCASE`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Category{}
	for rows.Next() {
		var c models.Category
		if err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt); err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, c)
	}
	writeJSON(w, 200, out)
}

func (s *Server) createCategory(w http.ResponseWriter, r *http.Request) {
	var in categoryInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateNameIconColor(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	ts := now()
	res, err := s.DB.Exec(`INSERT INTO categories(name,icon,color,created_at) VALUES(?,?,?,?)`,
		in.Name, in.Icon, in.Color, ts)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeErr(w, 409, "conflict", "category name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 201, models.Category{ID: id, Name: in.Name, Icon: in.Icon, Color: in.Color, CreatedAt: ts})
}

func (s *Server) updateCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in categoryInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateNameIconColor(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	res, err := s.DB.Exec(`UPDATE categories SET name=?,icon=?,color=? WHERE id=?`, in.Name, in.Icon, in.Color, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeErr(w, 409, "conflict", "category name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var c models.Category
	err = s.DB.QueryRow(`SELECT id,name,icon,color,created_at FROM categories WHERE id=?`, id).
		Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, c)
}

func forceFlag(r *http.Request) bool {
	v := r.URL.Query().Get("force")
	return v == "true" || v == "1"
}

func (s *Server) deleteCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var inUse int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE category_id=?`, id).Scan(&inUse); err != nil {
		s.fail(w, err)
		return
	}
	if inUse > 0 && !forceFlag(r) {
		writeErr(w, 409, "conflict", fmt.Sprintf("category is used by %d item(s); retry with ?force=true to clear it on those items", inUse))
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE items SET category_id=NULL WHERE category_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.Exec(`DELETE FROM categories WHERE id=?`, id)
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

type locationInput struct {
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
	Notes    string `json:"notes"`
}

// checkParent validates existence and rejects cycles. selfID 0 on create.
func (s *Server) checkParent(selfID int64, parentID *int64) (string, error) {
	if parentID == nil {
		return "", nil
	}
	if *parentID == selfID {
		return "parent_id must not be the location itself", nil
	}
	cur := *parentID
	for depth := 0; depth < 100; depth++ {
		var parent sql.NullInt64
		err := s.DB.QueryRow(`SELECT parent_id FROM locations WHERE id=?`, cur).Scan(&parent)
		if err == sql.ErrNoRows {
			return "parent_id does not exist", nil
		}
		if err != nil {
			return "", err
		}
		if !parent.Valid {
			return "", nil
		}
		if parent.Int64 == selfID {
			return "parent_id would create a cycle", nil
		}
		cur = parent.Int64
	}
	return "location hierarchy too deep", nil
}

func validateLocation(in *locationInput) string {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "name is required"
	}
	if msg := checkLen("name", in.Name, 200); msg != "" {
		return msg
	}
	return checkLen("notes", in.Notes, 2000)
}

func (s *Server) listLocations(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.Query(`SELECT id,name,parent_id,notes FROM locations ORDER BY name COLLATE NOCASE`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Location{}
	for rows.Next() {
		var loc models.Location
		var parent sql.NullInt64
		if err := rows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes); err != nil {
			s.fail(w, err)
			return
		}
		if parent.Valid {
			loc.ParentID = &parent.Int64
		}
		out = append(out, loc)
	}
	writeJSON(w, 200, out)
}

func (s *Server) createLocation(w http.ResponseWriter, r *http.Request) {
	var in locationInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateLocation(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	if msg, err := s.checkParent(0, in.ParentID); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	res, err := s.DB.Exec(`INSERT INTO locations(name,parent_id,notes) VALUES(?,?,?)`,
		in.Name, nullableInt(in.ParentID), in.Notes)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 201, models.Location{ID: id, Name: in.Name, ParentID: in.ParentID, Notes: in.Notes})
}

func (s *Server) updateLocation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in locationInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateLocation(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	if msg, err := s.checkParent(id, in.ParentID); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	res, err := s.DB.Exec(`UPDATE locations SET name=?,parent_id=?,notes=? WHERE id=?`,
		in.Name, nullableInt(in.ParentID), in.Notes, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	writeJSON(w, 200, models.Location{ID: id, Name: in.Name, ParentID: in.ParentID, Notes: in.Notes})
}

func (s *Server) deleteLocation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var items, children int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE location_id=?`, id).Scan(&items); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM locations WHERE parent_id=?`, id).Scan(&children); err != nil {
		s.fail(w, err)
		return
	}
	if (items > 0 || children > 0) && !forceFlag(r) {
		writeErr(w, 409, "conflict", fmt.Sprintf("location is used by %d item(s) and %d child location(s); retry with ?force=true to clear it", items, children))
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE items SET location_id=NULL WHERE location_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := tx.Exec(`UPDATE locations SET parent_id=NULL WHERE parent_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.Exec(`DELETE FROM locations WHERE id=?`, id)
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

// --- tags ---

func (s *Server) listTags(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.Query(`SELECT t.id,t.name,COUNT(it.item_id) FROM tags t LEFT JOIN item_tags it ON it.tag_id=t.id GROUP BY t.id ORDER BY t.name COLLATE NOCASE`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Tag{}
	for rows.Next() {
		var t models.Tag
		if err := rows.Scan(&t.ID, &t.Name, &t.Count); err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, t)
	}
	writeJSON(w, 200, out)
}

func (s *Server) createTag(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		writeErr(w, 400, "validation", "name must be 1-100 characters")
		return
	}
	res, err := s.DB.Exec(`INSERT INTO tags(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, in.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	var t models.Tag
	if err := s.DB.QueryRow(`SELECT id,name FROM tags WHERE name=? COLLATE NOCASE`, in.Name).Scan(&t.ID, &t.Name); err != nil {
		s.fail(w, err)
		return
	}
	status := 200
	if n, _ := res.RowsAffected(); n > 0 {
		status = 201
	}
	writeJSON(w, status, t)
}

func (s *Server) deleteTag(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	res, err := s.DB.Exec(`DELETE FROM tags WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- photos ---

var photoTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

func (s *Server) uploadPhoto(w http.ResponseWriter, r *http.Request) {
	itemID, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE id=?`, itemID).Scan(&n); err != nil {
		s.fail(w, err)
		return
	}
	if n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBytes+(1<<20))
	file, _, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "validation", "multipart field 'file' is required (max 10 MB)")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxPhotoBytes+1))
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(data) > maxPhotoBytes {
		writeErr(w, 413, "too_large", "photo exceeds 10 MB")
		return
	}
	mime := http.DetectContentType(data)
	ext, ok := photoTypes[mime]
	if !ok {
		writeErr(w, 415, "unsupported_media", "only JPEG, PNG, GIF or WebP images are accepted")
		return
	}
	name, err := auth.RandomName(16)
	if err != nil {
		s.fail(w, err)
		return
	}
	filename := name + ext
	path := filepath.Join(s.DataDir, "photos", filename)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.fail(w, err)
		return
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		s.fail(w, err)
		return
	}
	ts := now()
	res, err := s.DB.Exec(`INSERT INTO photos(item_id,filename,mime,size,created_at) VALUES(?,?,?,?,?)`,
		itemID, filename, mime, len(data), ts)
	if err != nil {
		_ = os.Remove(path)
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 201, models.Photo{ID: id, ItemID: itemID, Filename: filename, Mime: mime, Size: int64(len(data)), CreatedAt: ts})
}

func (s *Server) servePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var filename, mime string
	err := s.DB.QueryRow(`SELECT filename,mime FROM photos WHERE id=?`, id).Scan(&filename, &mime)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	f, err := os.Open(filepath.Join(s.DataDir, "photos", filepath.Base(filename)))
	if err != nil {
		writeErr(w, 404, "not_found", "photo file missing on disk")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, filepath.Base(filename), info.ModTime(), f)
}

func (s *Server) deletePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var filename string
	err := s.DB.QueryRow(`SELECT filename FROM photos WHERE id=?`, id).Scan(&filename)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.DB.Exec(`DELETE FROM photos WHERE id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	_ = os.Remove(filepath.Join(s.DataDir, "photos", filepath.Base(filename)))
	w.WriteHeader(http.StatusNoContent)
}

// --- loans ---

type loanInput struct {
	Borrower string  `json:"borrower"`
	DueAt    *string `json:"due_at"`
	Notes    string  `json:"notes"`
}

func (s *Server) createLoan(w http.ResponseWriter, r *http.Request) {
	itemID, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in loanInput
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Borrower = strings.TrimSpace(in.Borrower)
	if in.Borrower == "" || len([]rune(in.Borrower)) > 200 {
		writeErr(w, 400, "validation", "borrower is required (max 200 characters)")
		return
	}
	if msg := checkLen("notes", in.Notes, 2000); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	if in.DueAt != nil && !validDate(*in.DueAt) {
		writeErr(w, 400, "validation", "due_at must be YYYY-MM-DD or RFC3339")
		return
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE id=?`, itemID).Scan(&n); err != nil {
		s.fail(w, err)
		return
	}
	if n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	active, err := s.activeLoan(itemID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if active != nil {
		writeErr(w, 409, "conflict", "item is already on loan to "+active.Borrower)
		return
	}
	ts := now()
	var due any
	if in.DueAt != nil {
		due = *in.DueAt
	}
	res, err := s.DB.Exec(`INSERT INTO loans(item_id,borrower,loaned_at,due_at,notes) VALUES(?,?,?,?,?)`,
		itemID, in.Borrower, ts, due, in.Notes)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 201, models.Loan{ID: id, ItemID: itemID, Borrower: in.Borrower, LoanedAt: ts, DueAt: in.DueAt, Notes: in.Notes})
}

func (s *Server) returnLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	ts := now()
	res, err := s.DB.Exec(`UPDATE loans SET returned_at=? WHERE id=? AND returned_at IS NULL`, ts, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var count int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM loans WHERE id=?`, id).Scan(&count); err != nil {
			s.fail(w, err)
			return
		}
		if count == 0 {
			writeErr(w, 404, "not_found", "resource not found")
		} else {
			writeErr(w, 409, "conflict", "loan has already been returned")
		}
		return
	}
	ln, err := s.fetchLoan(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, ln)
}

func (s *Server) fetchLoan(id int64) (*models.Loan, error) {
	var ln models.Loan
	var due, ret sql.NullString
	err := s.DB.QueryRow(`SELECT loans.id,loans.item_id,items.title,loans.borrower,loans.loaned_at,
		loans.due_at,loans.returned_at,loans.notes FROM loans JOIN items ON items.id=loans.item_id
		WHERE loans.id=?`, id).
		Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes)
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if due.Valid {
		ln.DueAt = &due.String
	}
	if ret.Valid {
		ln.ReturnedAt = &ret.String
	}
	return &ln, nil
}

func (s *Server) listLoans(w http.ResponseWriter, r *http.Request) {
	where := ""
	switch r.URL.Query().Get("active") {
	case "", "false":
		// No filter unless active=true is explicit... but active=false
		// is read as "only returned" below for symmetry.
		if r.URL.Query().Get("active") == "false" {
			where = " WHERE loans.returned_at IS NOT NULL"
		}
	case "true":
		where = " WHERE loans.returned_at IS NULL"
	default:
		writeErr(w, 400, "validation", "active must be true or false")
		return
	}
	rows, err := s.DB.Query(`SELECT loans.id,loans.item_id,items.title,loans.borrower,loans.loaned_at,
		loans.due_at,loans.returned_at,loans.notes FROM loans JOIN items ON items.id=loans.item_id` +
		where + ` ORDER BY loans.loaned_at DESC, loans.id DESC`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Loan{}
	for rows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := rows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			s.fail(w, err)
			return
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		out = append(out, ln)
	}
	writeJSON(w, 200, out)
}

// --- stats ---

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	var total, activeLoans int
	var totalValue sql.NullInt64
	if err := s.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(purchase_price_cents),0) FROM items`).
		Scan(&total, &totalValue); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM loans WHERE returned_at IS NULL`).Scan(&activeLoans); err != nil {
		s.fail(w, err)
		return
	}
	by := func(query string) ([]map[string]any, error) {
		rows, err := s.DB.Query(query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id sql.NullInt64
			var name string
			var count int
			if err := rows.Scan(&id, &name, &count); err != nil {
				return nil, err
			}
			entry := map[string]any{"name": name, "count": count}
			if id.Valid {
				entry["id"] = id.Int64
			} else {
				entry["id"] = nil
			}
			out = append(out, entry)
		}
		return out, rows.Err()
	}
	byCategory, err := by(`SELECT c.id, COALESCE(c.name,'Uncategorised'), COUNT(items.id)
		FROM items LEFT JOIN categories c ON c.id=items.category_id
		GROUP BY c.id ORDER BY COUNT(items.id) DESC`)
	if err != nil {
		s.fail(w, err)
		return
	}
	byLocation, err := by(`SELECT l.id, COALESCE(l.name,'No location'), COUNT(items.id)
		FROM items LEFT JOIN locations l ON l.id=items.location_id
		GROUP BY l.id ORDER BY COUNT(items.id) DESC`)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"total_items":       total,
		"by_category":       byCategory,
		"by_location":       byLocation,
		"total_value_cents": totalValue.Int64,
		"active_loans":      activeLoans,
	})
}

// --- export / import ---

// ExportDoc is the JSON export/import format. Import replaces all
// inventory data (categories, locations, tags, items, loans) in one
// transaction, preserving IDs. Photo metadata is exported for
// reference but photo files are not embedded, so import ignores the
// photos field; use `agentic backup` for a complete copy.
type ExportDoc struct {
	Version    int               `json:"version"`
	ExportedAt string            `json:"exported_at"`
	Categories []models.Category `json:"categories"`
	Locations  []models.Location `json:"locations"`
	Tags       []models.Tag      `json:"tags"`
	Items      []*models.Item    `json:"items"`
	Loans      []models.Loan     `json:"loans"`
	Photos     []models.Photo    `json:"photos"`
}

func (s *Server) buildExport() (*ExportDoc, error) {
	doc := &ExportDoc{Version: 1, ExportedAt: now(),
		Categories: []models.Category{}, Locations: []models.Location{},
		Tags: []models.Tag{}, Items: []*models.Item{}, Loans: []models.Loan{}, Photos: []models.Photo{}}

	rows, err := s.DB.Query(`SELECT id,name,icon,color,created_at FROM categories ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c models.Category
		if err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		doc.Categories = append(doc.Categories, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	lrows, err := s.DB.Query(`SELECT id,name,parent_id,notes FROM locations ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var loc models.Location
		var parent sql.NullInt64
		if err := lrows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes); err != nil {
			lrows.Close()
			return nil, err
		}
		if parent.Valid {
			loc.ParentID = &parent.Int64
		}
		doc.Locations = append(doc.Locations, loc)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	trows, err := s.DB.Query(`SELECT id,name FROM tags ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var t models.Tag
		if err := trows.Scan(&t.ID, &t.Name); err != nil {
			trows.Close()
			return nil, err
		}
		doc.Tags = append(doc.Tags, t)
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return nil, err
	}

	irows, err := s.DB.Query(`SELECT ` + itemCols + itemFrom + ` ORDER BY items.id`)
	if err != nil {
		return nil, err
	}
	for irows.Next() {
		it, err := scanItem(irows)
		if err != nil {
			irows.Close()
			return nil, err
		}
		doc.Items = append(doc.Items, it)
	}
	irows.Close()
	if err := irows.Err(); err != nil {
		return nil, err
	}
	for _, it := range doc.Items {
		if err := s.enrich(it); err != nil {
			return nil, err
		}
		// Active loan is derivable from loans; keep export canonical.
		it.ActiveLoan = nil
	}

	loanRows, err := s.DB.Query(`SELECT id,item_id,borrower,loaned_at,due_at,returned_at,notes FROM loans ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for loanRows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := loanRows.Scan(&ln.ID, &ln.ItemID, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			loanRows.Close()
			return nil, err
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		doc.Loans = append(doc.Loans, ln)
	}
	loanRows.Close()
	if err := loanRows.Err(); err != nil {
		return nil, err
	}

	prows, err := s.DB.Query(`SELECT id,item_id,filename,mime,size,created_at FROM photos ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var p models.Photo
		if err := prows.Scan(&p.ID, &p.ItemID, &p.Filename, &p.Mime, &p.Size, &p.CreatedAt); err != nil {
			prows.Close()
			return nil, err
		}
		doc.Photos = append(doc.Photos, p)
	}
	prows.Close()
	return doc, prows.Err()
}

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	doc, err := s.buildExport()
	if err != nil {
		s.fail(w, err)
		return
	}
	switch format {
	case "json":
		w.Header().Set("Content-Disposition", `attachment; filename="agentic-export.json"`)
		writeJSON(w, 200, doc)
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="agentic-items.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"id", "title", "creator", "category", "format", "platform", "condition",
			"location", "barcode", "isbn", "purchase_price_cents", "purchase_date", "purchase_source",
			"rating", "tags", "notes", "created_at", "updated_at"})
		for _, it := range doc.Items {
			price, rating := "", ""
			if it.PurchasePriceCents != nil {
				price = strconv.FormatInt(*it.PurchasePriceCents, 10)
			}
			if it.Rating != nil {
				rating = strconv.Itoa(*it.Rating)
			}
			_ = cw.Write([]string{strconv.FormatInt(it.ID, 10), it.Title, it.Creator, it.CategoryName,
				it.Format, it.Platform, it.Condition, it.LocationName, it.Barcode, it.ISBN, price,
				it.PurchaseDate, it.PurchaseSource, rating, strings.Join(it.Tags, ";"), it.Notes,
				it.CreatedAt, it.UpdatedAt})
		}
		cw.Flush()
	default:
		writeErr(w, 400, "validation", "format must be json or csv")
	}
}

func (s *Server) importData(w http.ResponseWriter, r *http.Request) {
	// Imports can be larger than ordinary requests.
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	var doc ExportDoc
	if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
		writeErr(w, 400, "bad_json", "invalid JSON body: "+err.Error())
		return
	}
	if doc.Version != 1 {
		writeErr(w, 400, "validation", "version must be 1")
		return
	}
	for _, it := range doc.Items {
		in := models.ItemInput{Title: it.Title, Creator: it.Creator, CategoryID: it.CategoryID,
			Format: it.Format, Platform: it.Platform, Condition: it.Condition, LocationID: it.LocationID,
			Barcode: it.Barcode, ISBN: it.ISBN, PurchasePriceCents: it.PurchasePriceCents,
			PurchaseDate: it.PurchaseDate, PurchaseSource: it.PurchaseSource, Notes: it.Notes,
			Rating: it.Rating, Tags: it.Tags}
		if msg := validateItem(&in); msg != "" {
			writeErr(w, 400, "validation", fmt.Sprintf("item %d: %s", it.ID, msg))
			return
		}
		it.Title = in.Title
	}
	// Parents before children for locations.
	sort.SliceStable(doc.Locations, func(i, j int) bool {
		return doc.Locations[i].ParentID == nil && doc.Locations[j].ParentID != nil
	})

	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	// Defer FK checks to commit so location parent ordering is forgiving.
	if _, err := tx.Exec(`PRAGMA defer_foreign_keys = ON`); err != nil {
		s.fail(w, err)
		return
	}
	for _, stmt := range []string{
		`DELETE FROM loans`, `DELETE FROM item_tags`, `DELETE FROM photos`,
		`DELETE FROM items`, `DELETE FROM tags`, `DELETE FROM locations`, `DELETE FROM categories`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			s.fail(w, err)
			return
		}
	}
	ts := now()
	for _, c := range doc.Categories {
		created := c.CreatedAt
		if created == "" {
			created = ts
		}
		if _, err := tx.Exec(`INSERT INTO categories(id,name,icon,color,created_at) VALUES(?,?,?,?,?)`,
			nullID(c.ID), c.Name, c.Icon, c.Color, created); err != nil {
			writeErr(w, 400, "validation", "category import failed: "+err.Error())
			return
		}
	}
	for _, loc := range doc.Locations {
		if _, err := tx.Exec(`INSERT INTO locations(id,name,parent_id,notes) VALUES(?,?,?,?)`,
			nullID(loc.ID), loc.Name, nullableInt(loc.ParentID), loc.Notes); err != nil {
			writeErr(w, 400, "validation", "location import failed: "+err.Error())
			return
		}
	}
	for _, it := range doc.Items {
		created, updated := it.CreatedAt, it.UpdatedAt
		if created == "" {
			created = ts
		}
		if updated == "" {
			updated = created
		}
		res, err := tx.Exec(`INSERT INTO items(id,title,creator,category_id,format,platform,condition,
			location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			nullID(it.ID), it.Title, it.Creator, nullableInt(it.CategoryID), it.Format, it.Platform,
			it.Condition, nullableInt(it.LocationID), it.Barcode, it.ISBN,
			nullableInt(it.PurchasePriceCents), it.PurchaseDate, it.PurchaseSource, it.Notes,
			nullableRating(it.Rating), created, updated)
		if err != nil {
			writeErr(w, 400, "validation", "item import failed: "+err.Error())
			return
		}
		id := it.ID
		if id == 0 {
			id, _ = res.LastInsertId()
		}
		if err := setTags(tx, id, it.Tags); err != nil {
			s.fail(w, err)
			return
		}
	}
	for _, ln := range doc.Loans {
		var due, ret any
		if ln.DueAt != nil {
			due = *ln.DueAt
		}
		if ln.ReturnedAt != nil {
			ret = *ln.ReturnedAt
		}
		loaned := ln.LoanedAt
		if loaned == "" {
			loaned = ts
		}
		if _, err := tx.Exec(`INSERT INTO loans(id,item_id,borrower,loaned_at,due_at,returned_at,notes)
			VALUES(?,?,?,?,?,?,?)`, nullID(ln.ID), ln.ItemID, ln.Borrower, loaned, due, ret, ln.Notes); err != nil {
			writeErr(w, 400, "validation", "loan import failed: "+err.Error())
			return
		}
	}
	if _, err := tx.Exec(`INSERT INTO items_fts(items_fts) VALUES('rebuild')`); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 400, "validation", "import failed: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"imported": map[string]int{
			"categories": len(doc.Categories), "locations": len(doc.Locations),
			"items": len(doc.Items), "loans": len(doc.Loans),
		},
		"note": "photo files are not part of JSON import; existing photo records were cleared",
	})
}

func nullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}
