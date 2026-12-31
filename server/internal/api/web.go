// Read-only web UI, served by the server itself at /ui.
//
// Browsers cannot set a bearer header for navigation, so the UI
// uses a session cookie: POST /ui/login with the same token the app
// uses (admin or household) creates a random session whose SHA-256
// hash is stored in web_sessions (12h expiry); the cookie is
// HttpOnly + SameSite=Strict. The UI is strictly read-only — there
// are no write forms besides login/logout — and it enforces exactly
// the same visibility rules as the API for the signed-in principal.
// All rendering is server-side html/template (auto-escaped); no
// JavaScript is required.
package api

import (
	"database/sql"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/auth"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

const webSessionCookie = "agentic_session"
const webSessionTTL = 12 * time.Hour

// maxWebSessionsPerUser bounds stored sessions per principal
// (admin is user 0): repeated logins previously created a row each
// with only the 12h expiry to bound growth. The newest sessions
// are kept; logging in beyond the cap signs out the oldest.
const maxWebSessionsPerUser = 20

var webTemplates = template.Must(template.New("web").Funcs(template.FuncMap{
	"price": func(cents *int64) string {
		if cents == nil {
			return ""
		}
		return fmt.Sprintf("%d.%02d", *cents/100, *cents%100)
	},
	"stars": func(rating *int) string {
		if rating == nil {
			return ""
		}
		return strings.Repeat("★", *rating) + strings.Repeat("☆", 5-*rating)
	},
}).Parse(webHTML))

const webHTML = `{{define "head"}}<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · agentic</title>
<link rel="icon" href="/favicon.ico" sizes="16x16 32x32 48x48">
<link rel="icon" type="image/png" href="/favicon.png" sizes="32x32">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
<style>
body{font-family:system-ui,-apple-system,sans-serif;margin:0;background:#faf7f2;color:#222}
header{background:#2f3e46;color:#fff;padding:.7rem 1rem;display:flex;gap:1rem;align-items:center;flex-wrap:wrap}
header a{color:#fff;text-decoration:none;font-weight:600}
header nav a{font-weight:400;opacity:.9}
header .who{margin-left:auto;opacity:.85;font-size:.9em}
header form{display:inline}
header button{background:none;border:1px solid #ffffff66;color:#fff;border-radius:.4rem;padding:.2rem .6rem;cursor:pointer}
main{max-width:62rem;margin:0 auto;padding:1rem}
.card{background:#fff;border:1px solid #e5ded2;border-radius:.6rem;padding:1rem;margin:.6rem 0}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(13rem,1fr));gap:.8rem}
.grid .card{margin:0}
.card img{width:100%;height:10rem;object-fit:cover;border-radius:.4rem;background:#eee}
.muted{color:#666;font-size:.92em}
.badge{display:inline-block;background:#e8eef2;border-radius:1rem;padding:.05rem .55rem;font-size:.8em}
input[type=search],input[type=password]{padding:.5rem;border:1px solid #bbb;border-radius:.4rem;min-width:min(22rem,80vw)}
button.primary{background:#2f3e46;color:#fff;border:0;border-radius:.4rem;padding:.55rem 1rem;cursor:pointer}
table{border-collapse:collapse;width:100%}td,th{padding:.35rem .5rem;border-bottom:1px solid #eee;text-align:left}
.err{color:#a11}
</style></head><body>
<header><a href="/ui">agentic</a>
{{if .User}}<nav><a href="/ui">Items</a> · <a href="/ui/loans">Loans</a> · <a href="/ui/stats">Stats</a></nav>
<span class="who">{{.User}} ({{.Role}}) · read-only</span>
<form method="post" action="/ui/logout"><button type="submit">Sign out</button></form>{{end}}
</header><main>{{end}}
{{define "foot"}}</main></body></html>{{end}}

{{define "login"}}{{template "head" .}}
<div class="card"><h1>Sign in</h1>
<p class="muted">Enter your agentic token (the admin token or your household token). This web view is read-only.</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post" action="/ui/login">
<label>Token <input type="password" name="token" autocomplete="current-password" required></label>
<button class="primary" type="submit">Sign in</button>
</form></div>{{template "foot" .}}{{end}}

{{define "home"}}{{template "head" .}}
<form method="get" action="/ui">
<input type="search" name="q" value="{{.Query}}" placeholder="Search title, creator, notes, barcode…">
<button class="primary" type="submit">Search</button>
</form>
<p class="muted">{{.Total}} item(s){{if .Query}} matching “{{.Query}}”{{end}}</p>
<div class="grid">
{{range .Items}}<div class="card">
{{if .PhotoIDs}}<a href="/ui/items/{{.ID}}"><img src="/ui/photos/{{index .PhotoIDs 0}}" alt=""></a>{{end}}
<h3><a href="/ui/items/{{.ID}}">{{.Title}}</a></h3>
{{if .Creator}}<div>{{.Creator}}</div>{{end}}
<div class="muted">{{.CategoryName}}{{if .LocationName}} · {{.LocationName}}{{end}}{{if .Format}} · {{.Format}}{{end}}</div>
{{if .Rating}}<div>{{stars .Rating}}</div>{{end}}
{{if eq .Visibility "private"}}<span class="badge">private</span>{{end}}
{{if .ActiveLoan}}<span class="badge">on loan to {{.ActiveLoan.Borrower}}</span>{{end}}
</div>{{else}}<p>No items found.</p>{{end}}
</div>
{{if .Prev}}<a href="{{.Prev}}">← Previous</a>{{end}}
{{if .Next}}<a href="{{.Next}}">Next →</a>{{end}}
{{template "foot" .}}{{end}}

{{define "item"}}{{template "head" .}}
<div class="card"><h1>{{.Item.Title}}</h1>
{{range .Item.PhotoIDs}}<img src="/ui/photos/{{.}}" alt="" style="max-width:20rem;border-radius:.4rem;margin:.3rem">{{end}}
<table>
{{if .Item.Creator}}<tr><th>Creator</th><td>{{.Item.Creator}}</td></tr>{{end}}
{{if .Item.CategoryName}}<tr><th>Category</th><td>{{.Item.CategoryName}}</td></tr>{{end}}
{{if .Item.Format}}<tr><th>Format</th><td>{{.Item.Format}}{{if .Item.Platform}} ({{.Item.Platform}}){{end}}</td></tr>{{end}}
{{if .Item.Condition}}<tr><th>Condition</th><td>{{.Item.Condition}}</td></tr>{{end}}
{{if .Item.LocationName}}<tr><th>Location</th><td>{{.Item.LocationName}}</td></tr>{{end}}
{{if .Item.Barcode}}<tr><th>Barcode</th><td>{{.Item.Barcode}}</td></tr>{{end}}
{{if .Item.ISBN}}<tr><th>ISBN</th><td>{{.Item.ISBN}}</td></tr>{{end}}
{{if .Item.PurchasePriceCents}}<tr><th>Price</th><td>{{price .Item.PurchasePriceCents}}{{if .Item.PurchaseDate}} · {{.Item.PurchaseDate}}{{end}}{{if .Item.PurchaseSource}} · {{.Item.PurchaseSource}}{{end}}</td></tr>{{end}}
{{if .Item.Rating}}<tr><th>Rating</th><td>{{stars .Item.Rating}}</td></tr>{{end}}
{{if .Item.Tags}}<tr><th>Tags</th><td>{{range .Item.Tags}}<span class="badge">{{.}}</span> {{end}}</td></tr>{{end}}
<tr><th>Visibility</th><td>{{.Item.Visibility}}</td></tr>
{{if .Item.ActiveLoan}}<tr><th>On loan</th><td>to {{.Item.ActiveLoan.Borrower}} since {{.Item.ActiveLoan.LoanedAt}}{{if .Item.ActiveLoan.DueAt}}, due {{.Item.ActiveLoan.DueAt}}{{end}}</td></tr>{{end}}
{{if .Item.Notes}}<tr><th>Notes</th><td>{{.Item.Notes}}</td></tr>{{end}}
</table></div>
<p><a href="/ui">← All items</a></p>
{{template "foot" .}}{{end}}

{{define "loans"}}{{template "head" .}}
<h1>Loans</h1><div class="card"><table>
<tr><th>Item</th><th>Borrower</th><th>Loaned</th><th>Due</th><th>Returned</th></tr>
{{range .Loans}}<tr><td><a href="/ui/items/{{.ItemID}}">{{.ItemTitle}}</a></td><td>{{.Borrower}}</td>
<td>{{.LoanedAt}}</td><td>{{if .DueAt}}{{.DueAt}}{{end}}</td><td>{{if .ReturnedAt}}{{.ReturnedAt}}{{else}}—{{end}}</td></tr>
{{else}}<tr><td colspan="5">No loans.</td></tr>{{end}}
</table>{{if .Truncated}}<p class="muted">Showing the first 500 loans; older loans are in the app/API.</p>{{end}}</div>{{template "foot" .}}{{end}}

{{define "stats"}}{{template "head" .}}
<h1>Stats</h1><div class="card">
<p><strong>{{.Stats.total_items}}</strong> items · total recorded value
<strong>{{.Stats.total_value_cents}}</strong> cents · <strong>{{.Stats.active_loans}}</strong> active loan(s)</p>
<h2>By category</h2><table>{{range .Stats.by_category}}<tr><td>{{.name}}</td><td>{{.count}}</td></tr>{{end}}</table>
<h2>By location</h2><table>{{range .Stats.by_location}}<tr><td>{{.name}}</td><td>{{.count}}</td></tr>{{end}}</table>
<h2>By tag</h2><table>{{range .Stats.by_tag}}<tr><td>{{.name}}</td><td>{{.count}}</td></tr>{{end}}</table>
</div>{{template "foot" .}}{{end}}`

type webPage struct {
	Title     string
	User      string
	Role      string
	Error     string
	Query     string
	Total     int
	Items     []*models.Item
	Item      *models.Item
	Loans     []models.Loan
	Stats     map[string]any
	Prev      string
	Next      string
	Truncated bool
}

func (s *Server) webRender(w http.ResponseWriter, status int, name string, page webPage) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	// The API-wide CSP (default-src 'none') would block the inline
	// stylesheet and same-origin photos; the UI needs exactly those.
	h.Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	if err := webTemplates.ExecuteTemplate(w, name, page); err != nil {
		s.logger().Error("web render", "err", err)
	}
}

// webPrincipal resolves the session cookie. Revoked/deleted users'
// sessions stop working immediately.
func (s *Server) webPrincipal(r *http.Request) (principal, bool) {
	cookie, err := r.Cookie(webSessionCookie)
	if err != nil || cookie.Value == "" {
		return principal{}, false
	}
	var userID int64
	var expires, fingerprint string
	err = s.DB.QueryRowContext(r.Context(),
		`SELECT user_id, expires_at, token_fingerprint FROM web_sessions WHERE token_hash=?`,
		auth.Hash(cookie.Value)).Scan(&userID, &expires, &fingerprint)
	if err != nil {
		return principal{}, false
	}
	if exp, err := time.Parse(time.RFC3339, expires); err != nil || time.Now().UTC().After(exp) {
		_, _ = s.DB.ExecContext(r.Context(), `DELETE FROM web_sessions WHERE token_hash=?`, auth.Hash(cookie.Value))
		return principal{}, false
	}
	// The session is bound to the credential it was created with:
	// rotating the admin/household token (or changing AGENTIC_TOKEN)
	// ends existing web sessions.
	if userID == 0 {
		current := ""
		if s.EnvToken != "" {
			current = auth.Hash(s.EnvToken)
		} else {
			current, _ = db.GetSettingContext(r.Context(), s.DB, db.TokenHashKey)
		}
		if fingerprint == "" || current == "" || fingerprint != current {
			return principal{}, false
		}
		return principal{Name: "admin", Role: "admin", Admin: true}, true
	}
	var p principal
	var tokenHash string
	err = s.DB.QueryRowContext(r.Context(),
		`SELECT id,name,role,token_hash FROM household_users WHERE id=? AND revoked_at=''`, userID).
		Scan(&p.ID, &p.Name, &p.Role, &tokenHash)
	if err != nil || fingerprint == "" || fingerprint != tokenHash {
		return principal{}, false
	}
	if p.Role != "member" && p.Role != "readonly" {
		return principal{}, false
	}
	return p, true
}

// webAuth gates a page: unauthenticated browsers go to the login
// page. It also puts the principal in the request context so shared
// helpers (enrich, stats) apply the same visibility rules.
func (s *Server) webAuth(w http.ResponseWriter, r *http.Request) (*http.Request, principal, bool) {
	p, ok := s.webPrincipal(r)
	if !ok {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return r, p, false
	}
	return r.WithContext(withPrincipal(r.Context(), p)), p, true
}

func (s *Server) webRoot(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}

func (s *Server) webLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.webPrincipal(r); ok {
		http.Redirect(w, r, "/ui", http.StatusSeeOther)
		return
	}
	s.webRender(w, 200, "login", webPage{Title: "Sign in"})
}

// webLoginAllowed: session cookies are Secure, so login only works
// over HTTPS (e.g. TLS-terminating proxy) or on localhost, where
// browsers treat the origin as trustworthy. Plain-HTTP LAN login is
// refused rather than sending tokens/sessions in cleartext.
func webLoginAllowed(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	// TLS-terminating proxy on the same host: trust
	// X-Forwarded-Proto only when the direct peer is loopback,
	// so a LAN client cannot spoof it to get a Secure cookie
	// issued over plain HTTP.
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		// A proxy is in the path: only its https report from a
		// loopback peer counts; an http report means the client
		// leg was cleartext even though our peer is local.
		if !strings.EqualFold(proto, "https") {
			return false
		}
		peer := r.RemoteAddr
		if h, _, err := net.SplitHostPort(peer); err == nil {
			peer = h
		}
		ip := net.ParseIP(strings.Trim(peer, "[]"))
		return ip != nil && ip.IsLoopback()
	}
	// Direct plain-HTTP login only from a loopback peer. The Host
	// header is client-controlled: a LAN client could send
	// "Host: localhost" to the LAN address and previously pass.
	peer := r.RemoteAddr
	if h, _, err := net.SplitHostPort(peer); err == nil {
		peer = h
	}
	ip := net.ParseIP(strings.Trim(peer, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) webLogin(w http.ResponseWriter, r *http.Request) {
	if !webLoginAllowed(r) {
		s.webRender(w, 403, "login", webPage{Title: "Sign in", Error: "Web UI sign-in requires HTTPS or localhost; plain-HTTP network login is refused."})
		return
	}
	// Login-CSRF guard: browsers that send Sec-Fetch-Site must be
	// same-origin (or a direct navigation, "none").
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		s.webRender(w, 403, "login", webPage{Title: "Sign in", Error: "Cross-site login attempt blocked."})
		return
	}
	// Same failed-auth limiter as the API, keyed by IP + token
	// fingerprint, so the login form is not a guessing oracle.
	ip := s.clientIP(r)
	limiter := s.authLimiter()
	if err := r.ParseForm(); err != nil {
		s.webRender(w, 400, "login", webPage{Title: "Sign in", Error: "Bad request."})
		return
	}
	token := strings.TrimSpace(r.PostFormValue("token"))
	fingerprint := ""
	if token != "" {
		fingerprint = auth.Hash(token)[:16]
	}
	p, ok, err := s.authenticateToken(r.Context(), token)
	if err != nil {
		s.logger().Error("web login auth check failed", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	if !ok {
		if limiter.limited(ip, time.Now(), fingerprint) {
			w.Header().Set("Retry-After", "60")
			s.webRender(w, 429, "login", webPage{Title: "Sign in", Error: "Too many failed attempts; retry later."})
			return
		}
		limiter.recordFailure(ip, time.Now(), fingerprint)
		s.webRender(w, 401, "login", webPage{Title: "Sign in", Error: "That token was not recognised."})
		return
	}
	limiter.recordSuccess(ip, fingerprint)
	session, err := auth.Generate()
	if err != nil {
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	nowT := time.Now().UTC()
	// Expiry sweep, insert and per-user cap prune in one immediate
	// transaction so concurrent logins cannot race past the cap.
	// rowid breaks created_at ties (second resolution) in favour
	// of the most recently inserted sessions.
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.logger().Error("web session create", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM web_sessions WHERE expires_at<?`, nowT.Format(time.RFC3339)); err != nil {
		s.logger().Error("web session expiry sweep", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO web_sessions(token_hash,user_id,token_fingerprint,created_at,expires_at) VALUES(?,?,?,?,?)`,
		auth.Hash(session), p.ID, auth.Hash(token), nowT.Format(time.RFC3339), nowT.Add(webSessionTTL).Format(time.RFC3339)); err != nil {
		s.logger().Error("web session create", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM web_sessions WHERE user_id=? AND rowid NOT IN
		 (SELECT rowid FROM web_sessions WHERE user_id=?
		  ORDER BY created_at DESC, rowid DESC LIMIT ?)`,
		p.ID, p.ID, maxWebSessionsPerUser); err != nil {
		s.logger().Error("web session cap prune", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	if err := tx.Commit(); err != nil {
		s.logger().Error("web session create", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Sign in", Error: "Server error."})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: webSessionCookie, Value: session, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		MaxAge: int(webSessionTTL.Seconds()),
		Secure: true,
	})
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}

func (s *Server) webLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(webSessionCookie); err == nil {
		_, _ = s.DB.ExecContext(r.Context(), `DELETE FROM web_sessions WHERE token_hash=?`, auth.Hash(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: webSessionCookie, Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: -1, Secure: true,
	})
	http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
}

func (s *Server) webHome(w http.ResponseWriter, r *http.Request) {
	r, p, ok := s.webAuth(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(query)) > 500 {
		query = string([]rune(query)[:500])
	}
	// Same 32-term bound as the API search: 500 characters could
	// otherwise be ~250 one-letter FTS terms in one query.
	if terms := strings.Fields(query); len(terms) > 32 {
		query = strings.Join(terms[:32], " ")
	}
	page := 0
	if v := r.URL.Query().Get("page"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 100000 {
			page = n
		}
	}
	const perPage = 60
	frag, fragArgs := p.visibleItemSQL()
	where := frag
	args := append([]any{}, fragArgs...)
	join := ""
	if query != "" {
		join = ` JOIN items_fts ON items_fts.rowid = items.id`
		where += ` AND items_fts MATCH ?`
		args = append(args, ftsQuery(query))
	}
	var total int
	items := []*models.Item{}
	err := s.readSnapshot(ctx, func(q querier) error {
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM items`+join+` WHERE `+where, args...).Scan(&total); err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, `SELECT `+itemCols+itemFrom+join+` WHERE `+where+
			` ORDER BY items.title COLLATE NOCASE, items.id LIMIT ? OFFSET ?`,
			append(append([]any{}, args...), perPage, page*perPage)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			it, err := scanItem(rows)
			if err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return s.enrichBatch(ctx, q, items)
	})
	if err != nil {
		s.logger().Error("web home", "err", err)
		s.webRender(w, 500, "login", webPage{Title: "Error", Error: "Server error."})
		return
	}
	pageURL := func(n int) string {
		v := url.Values{}
		if query != "" {
			v.Set("q", query)
		}
		v.Set("page", strconv.Itoa(n))
		return "/ui?" + v.Encode()
	}
	pg := webPage{Title: "Items", User: p.Name, Role: p.Role, Query: query, Total: total, Items: items}
	if page > 0 {
		pg.Prev = pageURL(page - 1)
	}
	if (page+1)*perPage < total {
		pg.Next = pageURL(page + 1)
	}
	s.webRender(w, 200, "home", pg)
}

func (s *Server) webItem(w http.ResponseWriter, r *http.Request) {
	r, p, ok := s.webAuth(w, r)
	if !ok {
		return
	}
	id, valid := pathID(r)
	if !valid {
		s.webRender(w, 404, "login", webPage{Title: "Not found", User: p.Name, Role: p.Role, Error: "Item not found."})
		return
	}
	var it *models.Item
	err := s.readSnapshot(r.Context(), func(q querier) error {
		var err error
		it, err = s.fetchItem(r.Context(), q, id)
		return err
	})
	if err != nil || !canSee(p, it.Visibility, it.OwnerID) {
		s.webRender(w, 404, "login", webPage{Title: "Not found", User: p.Name, Role: p.Role, Error: "Item not found."})
		return
	}
	s.webRender(w, 200, "item", webPage{Title: it.Title, User: p.Name, Role: p.Role, Item: it})
}

func (s *Server) webLoans(w http.ResponseWriter, r *http.Request) {
	r, p, ok := s.webAuth(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT loans.id,loans.item_id,items.title,loans.borrower,
		loans.loaned_at,loans.due_at,loans.returned_at,loans.notes
		FROM loans JOIN items ON items.id=loans.item_id WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM item_visibility v
		WHERE v.item_id=items.id AND v.visibility<>'shared'
		AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))
		ORDER BY loans.returned_at IS NOT NULL, loans.loaned_at DESC, loans.id DESC LIMIT 501`, p.visibleArgs()...)
	if err != nil {
		s.webRender(w, 500, "login", webPage{Title: "Error", Error: "Server error."})
		return
	}
	defer rows.Close()
	loans := []models.Loan{}
	for rows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := rows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			s.webRender(w, 500, "login", webPage{Title: "Error", Error: "Server error."})
			return
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		loans = append(loans, ln)
	}
	truncated := len(loans) > 500
	if truncated {
		loans = loans[:500]
	}
	s.webRender(w, 200, "loans", webPage{Title: "Loans", User: p.Name, Role: p.Role, Loans: loans, Truncated: truncated})
}

func (s *Server) webStats(w http.ResponseWriter, r *http.Request) {
	r, p, ok := s.webAuth(w, r)
	if !ok {
		return
	}
	var stats map[string]any
	err := s.readSnapshot(r.Context(), func(q querier) error {
		var err error
		stats, err = computeStats(r.Context(), q, p)
		return err
	})
	if err != nil {
		s.webRender(w, 500, "login", webPage{Title: "Error", Error: "Server error."})
		return
	}
	s.webRender(w, 200, "stats", webPage{Title: "Stats", User: p.Name, Role: p.Role, Stats: stats})
}

func (s *Server) webPhoto(w http.ResponseWriter, r *http.Request) {
	r, p, ok := s.webAuth(w, r)
	if !ok {
		return
	}
	id, valid := pathID(r)
	if !valid {
		http.NotFound(w, r)
		return
	}
	var filename, mime string
	var itemID int64
	err := s.DB.QueryRowContext(r.Context(), `SELECT filename,mime,item_id FROM photos WHERE id=?`, id).
		Scan(&filename, &mime, &itemID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if visible, err := itemVisibleTo(r.Context(), s.DB, p, itemID); err != nil || !visible {
		http.NotFound(w, r)
		return
	}
	base := filepath.Base(filename)
	f, err := os.Open(filepath.Join(s.DataDir, "photos", base))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if visible, err := itemVisibleTo(r.Context(), s.DB, p, itemID); err != nil || !visible {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, base, info.ModTime(), f)
}
