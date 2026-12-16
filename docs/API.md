# agentic server API

Single-binary Go server (`server/`), SQLite storage, JSON over HTTP.

## Running

```sh
agentic serve                     # 127.0.0.1:8471, loopback only
agentic serve --addr 0.0.0.0:8471 # LAN opt-in (e.g. for the Android app)
agentic serve --data-dir DIR      # default: ~/.local/share/agentic (Linux),
                                  # ~/Library/Application Support/agentic (macOS)
agentic token                     # generate/rotate API token (printed once)
agentic backup backup.tar.gz      # DB + photos (.db path = database only)
agentic restore backup.tar.gz     # restore a backup (server stopped;
                                  # --force replaces existing data, kept aside)
agentic version
```

On first start, if no token exists and `AGENTIC_TOKEN` is unset, the server
generates one and prints it once (to stderr — under `brew services` that
means the service log file, so run `agentic token` first). Only the
SHA-256 hash is stored. `agentic token` rotates it and immediately
invalidates the previous token. `AGENTIC_TOKEN` in the environment
overrides the stored token while set.
`agentic backup` refuses to overwrite an existing destination file.
`AGENTIC_ADDR` and `AGENTIC_DATA_DIR` set the defaults that
`--addr`/`--data-dir` override. Binding a non-loopback address or
setting a short `AGENTIC_TOKEN` (<16 chars) logs a warning.

> The token is the only authentication and traffic is plain HTTP. Only expose
> the server on a network you trust (home LAN, Tailscale, …), never directly
> to the internet.

## Authentication & errors

All endpoints except `GET /api/v1/health` require:

```
Authorization: Bearer <token>
```

Errors are JSON with a stable machine-readable code:

```json
{"error": {"code": "validation", "message": "title is required"}}
```

Codes: `unauthorized` (401), `not_found` (404), `validation` / `bad_json`
(400), `conflict` (409), `too_large` (413), `unsupported_media` (415),
`method_not_allowed` (405, with `Allow`), `rate_limited` (429, after 30
failed auth attempts from one IP within a minute; see `Retry-After`),
`internal` (500). No CORS headers are sent (native client, not a browser).
JSON/CSV responses are gzipped when the client sends
`Accept-Encoding: gzip`. Every response carries `X-Request-Id`.

Base URL below: `http://127.0.0.1:8471/api/v1`. Examples assume
`TOKEN=...` and use `curl -H "Authorization: Bearer $TOKEN"`.

## Health

```
GET /health            → 200 {"status":"ok","version":"dev"}   (no auth)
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
  "active_loan": null,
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
on demand):

```sh
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"title":"Dune","creator":"Frank Herbert","category_id":1,
       "isbn":"9780441172719","rating":5,"purchase_price_cents":1299,
       "purchase_date":"2026-01-02","tags":["sci-fi","classic"]}' \
  http://127.0.0.1:8471/api/v1/items
```

Validation: title required (≤500 chars); other strings length-capped;
`rating` integer 0–5; `purchase_price_cents` ≥ 0; `purchase_date` `YYYY-MM-DD` or
RFC 3339; `category_id`/`location_id` must exist; ≤50 tags of ≤100 chars.
JSON bodies are capped at 1 MB.

### Photos

```
POST   /items/{id}/photos   multipart form, field "file" → 201 photo
GET    /photos/{id}         → image bytes (stored MIME type)
DELETE /photos/{id}         → 204
```

JPEG/PNG/GIF/WebP only (checked by decoding the image header, not the
filename), 10 MB max, at most 100 photos per item, dimensions at most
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
them all does not bring them back). `color` must be empty or a hex
colour (`#rgb`, `#rrggbb` or `#aarrggbb`).

```
GET    /categories        → 200 [{"id":1,"name":"Books","icon":"book","color":"#4e79a7","created_at":"..."}]
POST   /categories        {"name":"Vinyl","icon":"disc","color":"#333"} → 201 (409 if name exists, case-insensitive)
PUT    /categories/{id}   → 200
DELETE /categories/{id}   → 204 | 409 if items use it
DELETE /categories/{id}?force=true → 204, clearing category_id on those items
```

## Locations

Locations may nest via `parent_id` (cycles are rejected).

```
GET    /locations         → 200 [{"id":1,"name":"Shelf A","parent_id":null,"notes":""}]
POST   /locations         {"name":"Shelf A","parent_id":null,"notes":""} → 201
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

Tags are normally managed through item create/update (`"tags": [...]`).

## Loans

```
POST /items/{id}/loan     {"borrower":"Ada","due_at":"2027-01-01","notes":""}
                          → 201 loan | 409 if already on loan
POST /loans/{id}/return   → 200 loan | 409 if already returned
GET  /loans               → 200 [...]   (all, newest first)
GET  /loans?active=true   → only unreturned; active=false → only returned
GET  /loans?limit=100&offset=0 → optional pagination (limit max 1000)
```

Loan object: `{"id","item_id","item_title","borrower","loaned_at",
"due_at","returned_at","notes"}` (`item_title` always present;
`due_at`/`returned_at` nullable; an empty `due_at` is stored as null).
At most one active loan per item, enforced by the database.

## Stats

```
GET /stats → 200 {
  "total_items": 42,
  "by_category": [{"id":1,"name":"Books","count":30},
                  {"id":null,"name":"Uncategorised","count":2}],
  "by_location": [{"id":3,"name":"Shelf A","count":10}, ...],
  "total_value_cents": 123456,
  "active_loans": 2
}
```

## Export / import

```
GET  /export?format=json  → full dump (default)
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

Import bodies are capped at 32 MB. The whole document is validated
before anything changes (duplicate IDs/names, dangling references,
location cycles, more than one active loan per item, field lengths);
an invalid import is a 400 and leaves existing data untouched. Import
is transactional and **replaces** categories, locations, tags
(including tags no item uses), items and loans, preserving IDs.
Photo *files* are not embedded in JSON, so import clears photo
records **and deletes the photo files** and ignores the `photos`
field — use `agentic backup file.tar.gz` for a complete copy
including photos. The API token is not part of export/import.
CSV export prefixes cells starting with `=`, `+`, `-` or `@` with a
single quote so spreadsheets cannot execute them as formulas.
