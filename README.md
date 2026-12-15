# agentic — home inventory

A personal inventory system for property you own — books, DVDs, computer
games, music, and anything else you define. A small server runs on your Mac
(installed with Homebrew) and holds the database; a beautiful Android client
talks to it over your home network. No cloud, no account, no subscription:
your data stays on hardware you own, and can be exported at any time.

## Architecture

```
┌─────────────────────┐        LAN (HTTP + bearer token)        ┌──────────────────────┐
│  Android client     │ ───────────────────────────────────────▶ │  agentic server (Mac) │
│  Kotlin + Compose   │   REST API /api/v1 (see docs/API.md)     │  Go single binary     │
│  Material 3, Room   │ ◀─────────────────────────────────────── │  SQLite (embedded)    │
│  offline cache      │                                          │  photos on disk       │
└─────────────────────┘                                          └──────────────────────┘
```

- **`server/`** — Go service, single binary, embedded SQLite
  (modernc.org/sqlite, pure Go, no cgo), full-text search (FTS5), token
  authentication, structured logging, graceful shutdown.
- **`android/`** — Kotlin / Jetpack Compose / Material 3 client. Calm warm
  palette, large readable type, cover-art grid, dark mode, barcode scanning,
  offline cache (Room) with sync.
- **`Formula/agentic.rb`** — Homebrew formula (build from source,
  `brew services` support).
- **`docs/API.md`** — complete REST API reference.

## Features

- Items with title, creator, category, format/platform, condition, location,
  barcode/ISBN, purchase price/date/source, rating, notes, tags and photos.
- User-defined categories (seeded: Books, DVDs, Games, Music, Other) and
  nested locations (e.g. *Living room → Shelf 2*).
- Full-text search across title, creator, notes, barcode and ISBN, plus
  category/location/tag/on-loan filters and sorting.
- Loan tracking: lend an item, see what's out, mark it returned.
  Double-loans are rejected by the server.
- Statistics: totals, counts by category/location, total recorded value,
  active loans.
- Export to JSON (full fidelity) or CSV; transactional JSON import.
- Backup command: database only, or database + photos as a tarball.
- Android: barcode scanning (CameraX + ML Kit) to add or find items,
  offline browsing from cache, JSON/CSV export sharing.

## Install the server on a Mac (Homebrew)

> **Honesty note:** the formula has not yet been verified on a real Mac —
> see [Status and honesty](#status-and-honesty). The Go code itself is
> tested; the packaging is the unproven part.

From a clone of this repository:

```sh
brew install --HEAD ./Formula/agentic.rb
```

Then:

```sh
agentic token                        # generate/print API token (shown once; only its hash is stored)
agentic serve --addr 0.0.0.0:8471    # listen on your LAN for the Android client
brew services start agentic          # or run as a background service
```

Data lives in `~/Library/Application Support/agentic` on macOS
(`~/.local/share/agentic` on Linux): `agentic.db` plus a `photos/` folder.

### Build from source (any OS)

```sh
cd server
go build -o agentic ./cmd/agentic
./agentic serve --help
```

## Android client

Open `android/` in Android Studio and run, or build with JDK 17 + Android SDK:

```sh
cd android
gradle assembleDebug   # or ./gradlew once the wrapper is generated
```

On first launch enter the server address (e.g. `http://192.168.1.10:8471`)
and the token from `agentic token`, then tap **Test connection**.
See [`android/README.md`](android/README.md) for design notes and details.

## Security model — read this

- Bearer token over **plain HTTP**: appropriate for a trusted home LAN or a
  private overlay such as Tailscale. **Never expose the server directly to
  the internet.** For remote access use Tailscale/WireGuard or a
  TLS-terminating reverse proxy.
- Binds to `127.0.0.1:8471` by default; LAN access is explicit opt-in.
- Only the SHA-256 hash of the token is stored; constant-time comparison;
  `agentic token` rotates it. Android stores the token in unencrypted
  DataStore (documented limitation; encrypted storage is on the roadmap).
- No cloud, no telemetry. ML Kit scanning uses Google Play services on the
  phone; manual barcode entry always works as a fallback.

## Data, export and backup

```sh
agentic backup ~/agentic-backup.tar.gz   # database + photos
agentic backup ~/agentic.db              # database only
```

Export in the app (Settings) or via `GET /api/v1/export?format=json|csv`.
JSON import replaces the inventory transactionally; photo files are not
embedded in JSON (use the tar backup for a complete copy). The database is
plain SQLite — you are never locked in.

## Development

```sh
cd server && go vet ./... && go test ./...
```

CI (`.github/workflows/ci.yml`) runs Go vet/tests and an Android
`assembleDebug` build.

## Status and honesty

**Verified**
- Server: `go vet` clean, full test suite passing, live smoke test of the
  built binary (token, auth rejection, CRUD, search, loans, stats, export,
  backup, clean shutdown) on Linux.
- Android source hand-reviewed; unit tests written for DTO parsing,
  repository sync/offline behaviour, formatting and barcode checksums.

**Not yet verified — do not assume these work until tested**
- **Android compile and visuals.** No Android SDK/emulator was available in
  the build environment; the app has not been compiled or seen running.
  First CI/local build may surface small errors; design not visually
  checked on a device. Gradle wrapper jar not yet generated (properties
  present; CI uses setup-gradle).
- **Homebrew formula on a Mac.** No Mac/Homebrew available; written to
  Homebrew conventions but unproven; release `url` sha256 is a clearly
  marked TODO placeholder. `--HEAD` source installs are the intended path.
- **CI on GitHub** had not run at time of writing.
- Offline *writes* on Android are not queued — browsing works offline from
  cache, changes need a connection. Deliberate and documented, not faked.

## Roadmap

- Verify Android build in CI, generate Gradle wrapper, device screenshots.
- Verify brew formula on macOS; tagged release with real sha256.
- Encrypted token storage; offline write queue; multi-photo gallery;
  opt-in ISBN/barcode metadata lookup; mDNS discovery for pairing.

## Licence

Not yet chosen by the owner. Until a licence file is added, all rights are
reserved by default.
