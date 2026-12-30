# agentic server API

Single-binary Go server (`server/`), SQLite storage, JSON over HTTP.

## Running

```sh
agentic serve                     # 127.0.0.1:8471, loopback only
agentic serve --addr 0.0.0.0:8471 # LAN opt-in (e.g. for the Android app)
agentic serve --addr 0.0.0.0:8471 --mdns=false
                                  # LAN without mDNS advertising
agentic serve --data-dir DIR      # default: ~/.local/share/agentic (Linux),
                                  # ~/Library/Application Support/agentic (macOS)
agentic token                     # generate/rotate API token (printed once)
agentic backup backup.tar.gz      # DB + photos (.db path = database only)
agentic restore backup.tar.gz     # restore a backup (server stopped;
                                  # --force replaces existing data, kept aside)
agentic verify-backup backup.tar.gz  # restore-test a backup, no changes
agentic user add Ada [--role readonly]  # household token (shown once)
agentic user list|rotate Ada|remove Ada
agentic version
```

On first start, if no token exists and `AGENTIC_TOKEN` is unset, the server
generates one and prints it once (to stderr — under `brew services` that
means the service log file, so run `agentic token` first). Only the
SHA-256 hash is stored. `agentic token` rotates it and immediately
invalidates the previous token. `AGENTIC_TOKEN` in the environment
overrides the stored token while set.
`agentic backup` refuses to overwrite an existing destination file.
`agentic restore` requires the server stopped; the backup is staged
and validated (SQLite integrity + schema) before anything is moved.
If the data directory already contains a database it refuses unless
`--force` is given, in which case the previous data directory is
renamed aside to `<data-dir>.pre-restore-<YYYYMMDD-HHMMSS>` (never
deleted). The API token from the backup applies after restore.
`AGENTIC_ADDR` and `AGENTIC_DATA_DIR` set the defaults that
`--addr`/`--data-dir` override. Binding a non-loopback address or
setting a short `AGENTIC_TOKEN` (<16 chars) logs a warning.

### Local-network discovery (mDNS/DNS-SD)

When bound to a non-loopback address, the server advertises
`_agentic._tcp` over mDNS (RFC 6762/6763) so clients on the same
network can find it without knowing its IP. The loopback-only
default never advertises, and neither does a hostname bind that
resolves to loopback: auto is decided from the address actually
bound, not the configured string. `--mdns` forces advertising on and
`--mdns=false` forces it off (`AGENTIC_MDNS` likewise; unset means
auto as just described). `--mdns-name NAME` / `AGENTIC_MDNS_NAME`
sets the instance name (default `agentic on <hostname>`).

Records published: PTR `_agentic._tcp.local` → instance, SRV
(instance → `agentic-<hostname>.local:<port>`), TXT
(`txtvers=1`, `proto=http`, `path=/api/v1`, `version=<version>`),
and A records for the published IPv4 addresses (the bound address,
or the machine's LAN addresses for a wildcard bind). No token or
inventory data is ever advertised; discovery only saves typing the
address, and authentication is unchanged. Advertising is
IPv4-only, implemented on Linux and macOS, and best-effort: if the
multicast socket cannot be opened or announced, the server logs a
warning and serves on. A specific IPv6-only bind publishes nothing
(there is no IPv4 address clients could use). On shutdown a TTL-0
goodbye is sent so clients drop the service promptly. The Android
app discovers via NSD (`NsdManager`) on its setup screen. Discovery
is unauthenticated — any LAN device can advertise a fake
`_agentic._tcp` service — so clients must show the address they
found and users should confirm it is their server before sending
the token to it.

> The token is the only authentication and traffic is plain HTTP. Only expose
> the server on a network you trust (home LAN, Tailscale, …), never directly
> to the internet.

## Authentication & errors

There are two kinds of token. The original token (`agentic token`,
or `AGENTIC_TOKEN`) is the **admin** token: full access, household
user management, export/import. **Household tokens** (one per
person, created by the admin) have a role — `member` (read/write
shared data plus their own private data) or `readonly` (no writes,
crash-report upload excepted). Items and locations carry
`visibility` (`shared` default, or `private`) and `owner_id`;
private data belonging to another member is indistinguishable from
absent (404 / omitted), never 403. See "Household users" below.
`GET /api/v1/me` returns `{id, name, role, is_admin}` for the
presented token (admin is id 0). The read-only web UI at `/ui` uses
a session cookie instead of a bearer header (see below).

All `/api/v1` endpoints except `GET /api/v1/health` require:

```
Authorization: Bearer <token>
```

Errors are JSON with a stable machine-readable code:

```json
{"error": {"code": "validation", "message": "title is required"}}
```

| HTTP | `code` | When |
|---|---|---|
| 400 | `validation` | Field/query validation failed (message says which) |
| 400 | `bad_json` | Malformed JSON, unknown field, or more than one JSON value |
| 401 | `unauthorized` | Missing/invalid bearer token (`WWW-Authenticate` header set) |
| 403 | `forbidden` | Authenticated but not allowed: read-only token writing, member calling an admin-only endpoint (export/import, household management, crash-report read/delete, category/tag delete), or changing another owner's visibility |
| 404 | `not_found` | Unknown route, or no such resource (a non-numeric/non-positive `{id}` is also 404, not 400) |
| 405 | `method_not_allowed` | Right path, wrong method (`Allow` header lists the valid ones) |
| 409 | `conflict` | Duplicate category name, category/location in use, already on loan, loan already returned, photo limit reached |
| 413 | `too_large` | Body over its cap (1 MiB JSON, 128 KiB crash report, 32 MiB import, 10 MiB photo) or photo dimensions over the limit |
| 415 | `unsupported_media` | Photo is not a valid JPEG/PNG/GIF/WebP |
| 429 | `rate_limited` | Auth limiter tripped (below), or crash-report upload limit; `Retry-After` says how long to wait |
| 507 | `quota_exceeded` | A total cap is reached (items, loans, tags, photos, categories, locations or household users; see below) — delete some before adding more |
| 500 | `internal` | Server error; details are logged, not returned |

(`GET /health` is the exception: 503 with `{"status":"error",...}`,
not the error envelope, when the database is unreachable.)

**Auth rate limiting.** Only *failed* authentication attempts count:
30 failures from one source IP within a sliding 60-second window
trips the limiter, after which every request from that IP — even one
with the correct token — gets 429 until old failures age out of the
window. A successful authentication clears that IP's failure history,
so normal use never trips it. The IP is the TCP peer address by default. Behind a reverse proxy,
pass `--trusted-proxies <CIDRs>` (or `AGENTIC_TRUSTED_PROXIES`) naming
only your proxy addresses; then `X-Forwarded-For` is walked
right-to-left past trusted hops to find the client. Without it,
`X-Forwarded-For` is ignored and proxied clients share one bucket.
Never list a network you do not control — a client that can spoof
the header could evade the limiter. `GET /health`
is exempt.

**Strict JSON.** Request bodies must contain exactly one JSON value,
and unknown fields are rejected with 400 `bad_json` rather than
silently ignored — a misspelled field name is an error, not a no-op.
Send only the fields documented for each endpoint. (This includes
import: send back an export document as-is.)

**Idempotency.** `POST` creates (items, categories, locations, tags,
loans, photo upload, import) accept an `Idempotency-Key` header.
(Crash-report upload instead de-duplicates on its
`client_report_id` field; see below.)
Send a UUID per logical operation and reuse it verbatim on retry:
a replay returns the original response with
`Idempotency-Replayed: true` instead of creating a duplicate.
The same key with a different body is 409 `idempotency_conflict`.
Keys are retained 7 days and cleared by import.

Category and tag names are unique under Unicode simple case-folding
(`Éclair` and `éclair` collide). Photo uploads have EXIF/XMP/comment
metadata stripped before storage, so stored bytes may differ from
the uploaded file.

No CORS headers are sent (native client, not a browser).
JSON/CSV responses are gzipped when the client sends
`Accept-Encoding: gzip`. Every response carries `X-Request-Id`.

Base URL below: `http://127.0.0.1:8471/api/v1`. Examples assume
`TOKEN=...` and use `curl -H "Authorization: Bearer $TOKEN"`.

## Health

```
GET /health            → 200 {"status":"ok"}   (no auth, no version)
                      → 503 {"status":"error",...} if the DB is unreachable
```

## Items

Item object:

```json
{
  "id": 1, "title": "Dune", "creator": "Frank Herbert",
  "category_id": 1, "category_name": "Books",
  "format": "Paperback", "platform": "", "condition": "Good",
  "location_id": 3, "location_name": "Shelf A",
  "barcode": "9780441172719", "isbn": "9780441172719",
  "purchase_price_cents": 1299, "purchase_date": "2026-01-02",
  "purchase_source": "Bookshop", "notes": "", "rating": 5,
  "tags": ["sci-fi"], "photo_ids": [7],
  "active_loan": null, "visibility": "shared", "owner_id": null,
  "created_at": "2026-12-15T22:00:00Z", "updated_at": "2026-12-15T22:00:00Z"
}
```

`category_id`, `location_id`, `purchase_price_cents` and `rating` are
nullable. `category_name`/`location_name` are always present (`""` when
the item has no category/location). `active_loan` is the open loan object or
`null`. `PUT` is a full replacement, not a merge: fields absent from the
body become empty/null, so clearing a field in a client does clear it.

### List / search

```
GET /items?q=dune&category_id=1&location_id=3&tag=sci-fi&loaned=false
           &sort=title&limit=50&offset=0
→ 200 {"items": [ ... ], "total": 42}
```

- `q` — full-text search (FTS5, prefix matching) over title, creator,
  notes, barcode and ISBN. Multiple words are ANDed.
- `category_id`, `location_id` — exact filters.
- `tag` — exact tag name, case-insensitive.
- `loaned` — `true` = currently on loan, `false` = not on loan.
- `sort` — `title` (default), `created`, `updated` (newest first).
- `limit` — default 50, max 500. `offset` — default 0, max 1000000.
- `q` — at most 500 characters / 32 terms; operators like `OR` are
  treated as literal terms, not FTS syntax.

### Create / read / update / delete

```
POST   /items        → 201 item
GET    /items/{id}   → 200 item | 404
PUT    /items/{id}   → 200 item   (full replacement, same body as POST)
DELETE /items/{id}   → 204        (photos and loans are removed too)
```

Create/update body (only `title` is required; `tags` are names, created
on demand). Optional household fields: `"visibility": "shared"|"private"`
and `"owner_id": <household user id>`. Absent on create means shared,
owned by the creator (admin-created: `owner_id` null); absent on PUT
means unchanged. Only the owner or admin may change them; members may
only own data themselves. A shared item in another member's private
location is returned with `location_id: null, location_name: ""`, and
a PUT that leaves `location_id` null preserves that hidden location.
`GET /items/{id}` sends a principal-scoped
`ETag: "u<principal_id>-<updated_at>"` (representations differ per
principal, so another member's ETag never validates) and honours an
exact `If-None-Match` with 304. The same value may be sent as
`If-Match` on PUT; a bare `<updated_at>` is also accepted there.

```sh
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"title":"Dune","creator":"Frank Herbert","category_id":1,
       "isbn":"9780441172719","rating":5,"purchase_price_cents":1299,
       "purchase_date":"2026-01-02","tags":["sci-fi","classic"]}' \
  http://127.0.0.1:8471/api/v1/items
```

Validation (lengths are in characters/runes, after trimming
whitespace; exceeding any cap is 400 `validation`):

| Field | Cap |
|---|---|
| `title` (required), `creator`, `purchase_source` | 500 |
| `format`, `platform`, `condition` | 200 |
| `barcode`, `isbn` | 100 |
| `notes` | 10000 |
| `tags` | ≤50 tags, each 1–100 |

`rating` integer 0–5 (or null); `purchase_price_cents` 0–100,000,000,000 (or null);
`purchase_date` `YYYY-MM-DD` or RFC 3339 (or empty);
`category_id`/`location_id` must exist if given. JSON bodies are
capped at 1 MiB (413 `too_large` over that).

**Total caps.** The server holds at most 100,000 items, 100,000
loans (returned history included), 100,000 tags and 100,000 photos
in total — the same row cap as JSON import/export, so an at-cap
inventory still exports a row-wise re-importable document.
Categories and locations are likewise capped at 100,000 and
household users at 1,000. Creating past a cap is 507
`quota_exceeded` with a message naming the cap; nothing is
partially created. Data already over a cap (from an older version
or a restored backup) stays readable, editable, returnable and
deletable — only creating more is refused until deletions bring
the total back under the cap. Tags created on demand through item
create/update/import count towards the tag cap just like
`POST /tags`; reusing an existing tag at the cap is always fine.

### Photos

```
POST   /items/{id}/photos   multipart form, field "file" → 201 photo
GET    /photos/{id}         → image bytes (stored MIME type)
DELETE /photos/{id}         → 204
```

JPEG/PNG/GIF/WebP only (checked by decoding the image header, not the
filename), 10 MiB max, at most 100 photos per item, 100,000 photos
and 10 GiB of photos in total (507 `quota_exceeded` over either),
dimensions at most
20000px per side / 60 megapixels. Files live under `<data-dir>/photos/`.
`GET /photos/{id}` sends an `ETag` and
`Cache-Control: private, max-age=31536000, immutable` (photo content
never changes under an ID), so clients can cache aggressively and
revalidate with `If-None-Match`. The 201 response is
`{"id","item_id","filename","mime","size","created_at"}`.

```sh
curl -H "Authorization: Bearer $TOKEN" -F file=@cover.jpg \
  http://127.0.0.1:8471/api/v1/items/1/photos
```

## Categories

Seeded on first run only: Books, DVDs, Games, Music, Other (deleting
them all does not bring them back). `name` required, ≤200 chars;
`icon` ≤100 chars; `color` must be empty or a hex colour (`#rgb`,
`#rrggbb` or `#aarrggbb`).

```
GET    /categories        → 200 [{"id":1,"name":"Books","icon":"book","color":"#4e79a7","created_at":"..."}]
POST   /categories        {"name":"Vinyl","icon":"disc","color":"#333"} → 201 (409 if name exists, case-insensitive)
PUT    /categories/{id}   → 200
DELETE /categories/{id}   → 204 | 409 if items use it
DELETE /categories/{id}?force=true → 204, clearing category_id on those items
```

## Locations

Locations may nest via `parent_id` (cycles are rejected). `name`
required, ≤200 chars; `notes` ≤2000 chars.

```
GET    /locations         → 200 [{"id":1,"name":"Shelf A","parent_id":null,"notes":"","visibility":"shared","owner_id":null}]
POST   /locations         {"name":"Shelf A","parent_id":null,"notes":"","visibility":"private"} → 201
PUT    /locations/{id}    → 200
DELETE /locations/{id}    → 204 | 409 if items or child locations use it
DELETE /locations/{id}?force=true → 204, clearing references
```

## Tags

```
GET    /tags        → 200 [{"id":1,"name":"sci-fi","count":3}]
POST   /tags        {"name":"sci-fi"} → 201, or 200 with the existing tag
DELETE /tags/{id}   → 204 (also removes it from all items)
```

Tag `name` is 1–100 chars. Tags are normally managed through item
create/update (`"tags": [...]`).

## Loans

```
POST /items/{id}/loan     {"borrower":"Ada","due_at":"2027-01-01","notes":""}
                          → 201 loan | 409 if already on loan
POST /loans/{id}/return   → 200 loan | 409 if already returned
GET  /loans               → 200 [...]   (all, newest first)
GET  /loans?active=true   → only unreturned; active=false → only returned
GET  /loans?limit=100&offset=0 → optional pagination (limit max 1000)
```

`borrower` is required, ≤200 chars; `notes` ≤2000 chars; `due_at`
is `YYYY-MM-DD` or RFC 3339 (or empty/null). At most 100,000 loans
in total, returned history included (507 `quota_exceeded` over
that; returning a loan is never blocked by the cap).
Loan object: `{"id","item_id","item_title","borrower","loaned_at",
"due_at","returned_at","notes"}` (`item_title` always present;
`due_at`/`returned_at` nullable; an empty `due_at` is stored as null).
At most one active loan per item, enforced by the database.

## Stats

All figures cover only items visible to the requesting principal.
The original fields keep their shapes; the rest are additive.
`by_category`/`by_location` entries also carry `value_cents`.
Responses carry a principal-scoped `ETag`; an exact `If-None-Match`
yields 304. Group lists are capped (`by_category`/`by_location`/
`by_purchase_year` at 1000, top lists as noted); the `truncated`
object names any capped list instead of truncating silently.

```
GET /stats → 200 {
  "total_items": 42,
  "by_category": [{"id":1,"name":"Books","count":30,"value_cents":12345},
                  {"id":null,"name":"Uncategorised","count":2,"value_cents":0}],
  "by_location": [{"id":3,"name":"Shelf A","count":10,"value_cents":999}, ...],
  "total_value_cents": 123456,
  "active_loans": 2,
  "by_tag": [{"name":"sci-fi","count":12}, ...],        // top 100
  "by_format": [...], "by_platform": [...], "by_condition": [...],
  "by_purchase_year": [{"name":"2024","count":5}, ...],
  "top_creators": [{"name":"Frank Herbert","count":4}, ...],  // top 20
  "ratings": {"rated":30,"unrated":12,"average":4.2,
              "distribution":[{"rating":5,"count":10}, ...]},
  "value": {"priced_items":35,"unpriced_items":7,"min_cents":100,
            "max_cents":9999,"average_cents":3527.4},
  "completeness": {"without_photo":3,"without_location":1,
            "without_category":2,"without_barcode_or_isbn":9,
            "photos":51,"duplicate_barcode_groups":1,
            "duplicate_barcode_items":2},
  "visibility": {"shared":40,"private":2},
  "added": {"last_30_days":3,"last_90_days":8,"last_365_days":42},
  "added_by_month": [{"name":"2026-12","count":3}, ...],
  "loans": {"active":2,"overdue":1,"due_next_7_days":1,"returned":17,
            "average_loan_days":21.5}
}
```

Averages are `null` when there is nothing to average. A shared item
in another member's private location counts under "No location" in
that member's `by_location`.

## Export / import

Export and import are **admin-only** (403 for household tokens):
an export contains every member's private data. Item/location
objects in the export carry `visibility`/`owner_id`; importing a
document whose `owner_id` does not exist on this server keeps the
item/location private with `owner_id: null` (admin-only) rather
than sharing it or failing. Pre-household exports (no visibility
fields) import as shared. A successful export records
`last_export_at` for the export reminder (see backup status).

```
GET  /export?format=json  → inventory dump (default; photos metadata-only, see below)
GET  /export?format=csv   → items as CSV (tags joined with ";")
POST /import              → replace all inventory data from a JSON export
```

JSON format (`version: 1`):

```json
{
  "version": 1, "exported_at": "2026-12-15T22:00:00Z",
  "categories": [ ... ], "locations": [ ... ], "tags": [ ... ],
  "items": [ ...item objects including tags... ],
  "loans": [ ... ], "photos": [ ...metadata only... ]
}
```

CSV columns, in order (header row included; `category`/`location`
are names, not IDs; `purchase_price_cents`/`rating` are empty when
null; `tags` are joined with `;`; no photo or loan data):

```
id,title,creator,category,format,platform,condition,location,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,rating,tags,notes,created_at,updated_at
```

Downloads carry `Content-Disposition: attachment` with filename
`agentic-export.json` or `agentic-items.csv`. An unknown `format`
is 400 `validation`. CSV cells starting with `=`, `+`, `-`, `@`, tab
or carriage return are prefixed with a single quote so spreadsheets
cannot execute them as formulas.

> **Warning — import deletes your photos.** Photo files are not
> embedded in JSON, so import clears all photo records **and deletes
> the photo files from disk**, and ignores the `photos` field. Take
> an `agentic backup file.tar.gz` first if you want them back.

Import bodies are capped at 32 MiB. The whole document is validated
before anything changes (duplicate IDs/names, dangling references,
location cycles, more than one active loan per item, the same field
length caps as the individual endpoints, at most 100000 rows in each
of categories/locations/tags/items/loans, and at most 100000 tags
in total including tags named only on items); an invalid import is
a 400 `validation` and leaves existing data untouched. Import is
transactional and **replaces** categories, locations, tags
(including tags no item uses), items and loans, preserving IDs
(every ID must be a positive integer). The API token is not part of
export/import. On success:

```
POST /import → 200 {
  "imported": {"categories": 5, "locations": 3, "tags": 12,
               "items": 42, "loans": 4},
  "note": "photo files are not part of JSON import; existing photo records and files were cleared"
}
```

## Crash reports (opt-in, local only)

A dedicated reports section for opt-in crash reporting from the
Android client. Reporting is **off by default** in the app; when
the user turns it on, reports queued on the phone upload to this
server — the user's own machine — and nowhere else. There is no
third-party crash service and no telemetry. All four endpoints
require the bearer token like everything else.

```
POST   /crash-reports        → 201 report (200 if client_report_id already stored)
GET    /crash-reports?limit=50&offset=0
                             → 200 {"crash_reports": [summaries], "total": N}
GET    /crash-reports/{id}   → 200 report (with stack_trace) | 404
DELETE /crash-reports/{id}   → 204 | 404
```

Create body (strict JSON; only `occurred_at` and `stack_trace`
are required):

```sh
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"client_report_id":"11111111-2222-3333-4444-555555555555",
       "occurred_at":"2026-12-28T10:15:00Z","app_version":"0.1.0",
       "android_version":"Android 15 (SDK 35)","device_model":"Pixel 8",
       "exception_type":"java.lang.IllegalStateException",
       "stack_trace":"java.lang.IllegalStateException: boom\n\tat ..."}' \
  http://127.0.0.1:8471/api/v1/crash-reports
```

Report object: `{"id","client_report_id","occurred_at",
"created_at","app_version","android_version","device_model",
"exception_type","stack_trace"}`. `occurred_at` is the client's
crash time (RFC 3339, normalised to UTC; more than 24 hours in
the future or before 2020 is 400 `validation`); `created_at` is
the server receipt time. List summaries omit `stack_trace` so a
page never ships hundreds of traces; `limit` defaults to 50 and
is clamped to 500, `offset` defaults to 0. Newest first.

Limits and privacy:

- Body capped at 128 KiB (413 `too_large`); `stack_trace` at
  32768 characters; `app_version`/`android_version` at 100,
  `device_model`/`exception_type` at 200 (400 `validation`).
- Uploads are rate-limited per source IP to 30 stored reports
  per hour (authenticated requests only; invalid uploads and
  replays of an already-stored `client_report_id` do not count):
  429 `rate_limited` with `Retry-After` in seconds. The client
  keeps its queue and retries on a later launch.
- `client_report_id` (optional, ≤64 chars of letters/digits/
  `-`/`_`) is a random per-report id the client generates so a
  retried upload after a lost response returns the original
  report with 200 instead of duplicating it. It identifies the
  report, not the user or device.
- **Scrubbing, defence in depth.** The client scrubs before
  queueing and the server scrubs again before storage, redacting
  recognised credential shapes even if a client sends one:
  `Authorization`/`Bearer` values, `token=`/
  `password:`/`api_key=`-style fields (including camelCase
  keys such as `authToken`/`userPassword`, multiword
  passphrase values, JSON-style fields and URL query
  parameters), credentials embedded in URLs
  (`scheme://user:pass@host`), home-directory paths
  (`/home/<user>/`, `/Users/<user>/`, `C:\Users\<user>\`),
  Android shared-storage paths, email addresses, JWTs and long
  hex strings (the token shape) are replaced with `[redacted]`.
  Scrubbing is pattern-based and cannot be perfect — an error
  message embedding personal data in some other shape can still
  get through — which is why reporting is opt-in and reports are
  deletable. Control characters are stripped.
- **Retention.** At most the newest 500 reports are kept, and
  reports older than 90 days (by receipt time) are pruned.
  Pruning is opportunistic — on report create, list and get —
  not a background job, so a report can outlive 90 days if nobody
  touches these endpoints, but it is deleted on next access.
- Crash reports are **not** part of export/import: an inventory
  export never carries them, and an import neither deletes nor
  resurrects them. They are in the database (schema v3 table
  `crash_reports`), so a database backup includes them; delete
  reports first if you do not want them in a backup you share.

## Household users

Admin-only management; tokens are returned exactly once and only
their SHA-256 hashes are stored. Names are unique case-insensitively.

```
GET    /household/users            → 200 {"users":[{"id":1,"name":"Ada","role":"member","created_at":"..."}]}
POST   /household/users            {"name":"Ada","role":"member"|"readonly"}
                                   → 201 {"id":1,"name":"Ada","role":"member","created_at":"...","token":"<shown once>"}
PUT    /household/users/{id}       {"name":"Ada","role":"readonly","revoked":true}
                                   → 200 user (revoked absent/false un-revokes)
POST   /household/users/{id}/token → 200 {"id":1,"token":"<shown once>"} (old token dies, sessions dropped)
DELETE /household/users/{id}       → 204
GET    /me                         → 200 {"id":1,"name":"Ada","role":"member","is_admin":false}
```

Deleting a user clears ownership of their items/locations: private
ones become admin-only private (never silently shared), shared ones
stay shared. Category/tag deletion and location force-delete are
admin-only because they would otherwise touch or reveal private
items. Crash reports may be uploaded by any token but read/deleted
only by admin. Idempotency keys are scoped per principal.

## Delta sync

For offline clients; replaces full re-downloads after the first sync.

```
GET /sync                          → snapshot
GET /sync?since=<cursor>&limit=500 → delta (limit default 500, max 1000)
```

Snapshot response:

```json
{"mode":"snapshot","reset_required":false,
 "cursor":"<opaque>","next_cursor":"<opaque>","has_more":false,
 "snapshot":{"items":[...],"categories":[...],"locations":[...],
             "tags":[...],"loans":[...],"photos":[...]},
 "changes":[],"tombstones":[]}
```

Delta response:

```json
{"mode":"delta","reset_required":false,
 "cursor":"<opaque>","next_cursor":"<opaque>","has_more":true,
 "changes":[{"seq":123,"entity":"item","id":7,"action":"upsert",
             "changed_at":"2026-12-30T07:00:00Z","data":{...item...}},
            {"seq":124,"entity":"item","id":9,"action":"delete",
             "changed_at":"...","data":null}],
 "tombstones":[{"entity":"item","id":9,"seq":124,"changed_at":"..."}]}
```

Contract for clients (Android):

- Treat cursors as opaque strings; store `next_cursor` after
  applying a page. Apply each page atomically, then page while
  `has_more` is true.
- Entities are `item`, `category`, `location`, `tag`, `loan`,
  `photo`. `data` is the entity's current full object (same shape
  as the corresponding GET endpoint; photo data is metadata only —
  fetch bytes via `GET /photos/{id}`).
- Changes in a page are coalesced to the latest change per entity.
- `action:"delete"` is a tombstone: remove the entity from the
  local cache. An entity that became private to another household
  member is delivered to you as a delete tombstone, so cached
  copies are evicted. Snapshot/delta content is always scoped to
  the presenting token's visibility.
- `reset_required:true` with `mode:"snapshot"` means the cursor
  was too old (change log pruned: tombstones kept 180 days /
  100k rows), from the future, or crossed an import: discard the
  local cache and store the snapshot + `next_cursor`.
- When already at the head cursor, send the previous response's
  `ETag` as `If-None-Match` to get `304` with no body.
- A malformed cursor is 400 `validation`.

## Automatic backups and backup status

While serving, automatic backups run every 24h by default
(`--backup-interval`/`AGENTIC_BACKUP_INTERVAL`, a duration or
`off`; `--backup-dir`/`AGENTIC_BACKUP_DIR`, default
`<data-dir>/backups`; `--backup-retain`/`AGENTIC_BACKUP_RETAIN`,
default 7). Each `agentic-auto-<timestamp>.tar.gz` backup is
restore-tested immediately (extracted to staging and put through
full restore validation), the newest backup is re-tested weekly,
and only automatic-pattern files are pruned. `agentic
verify-backup <path>` runs the same restore test manually.

```
GET /backup-status → 200 {
  "last_backup_at": "..."|null, "last_restore_test_at": "..."|null,
  "last_export_at": "..."|null,
  "backup_due": false, "restore_test_due": false,
  "export_reminder_due": true,
  "backup_interval_hours": 24, "export_reminder_days": 30,
  "last_backup_error": null, "last_restore_test_error": null,
  "last_backup_path": "/path/..."   // admin only
}
```

`export_reminder_due` turns true when no export has been recorded
for `--export-reminder-days` (default 30); clients should surface
it as a reminder to export a copy in addition to backups.

## Read-only web UI

`GET /` redirects to `/ui`. Sign in at `/ui/login` with any token
(admin or household); the server sets an HttpOnly, SameSite=Strict
session cookie (12h, hash stored server-side, dropped on logout /
token rotation / user deletion; at most 20 sessions per user are
kept, so signing in again beyond that signs out the oldest).
Pages: `/ui` (search + item grid),
`/ui/items/{id}`, `/ui/loans`, `/ui/stats`, `/ui/photos/{id}`.
The UI is strictly read-only and enforces the same visibility
rules as the API for the signed-in principal. Failed logins share
the API auth rate limiter.
