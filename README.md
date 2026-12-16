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

The formula is **HEAD-only** for now (no tagged release, so no
`url`/`sha256` yet — there is no placeholder checksum to trip over).
This repository is private and is not named `homebrew-*`, so the short
`brew tap Maisie-the-cat/agentic` form cannot work (it would look for a
`homebrew-agentic` repo). Use the two-argument tap form with an explicit
URL/path; `Formula/` at the repo root is a recognised tap layout.
From a clone of this repository:

```sh
brew tap Maisie-the-cat/agentic "$(pwd)"
brew install --HEAD Maisie-the-cat/agentic/agentic
```

(`brew install ./Formula/agentic.rb` is not used: current Homebrew loads
formulae from taps, not arbitrary file paths. Note Homebrew still clones
the formula's `head` URL from GitHub at install time, so git access to
this private repo is needed either way. All of this is unverified until
run on a real Mac.)

Then:

```sh
agentic token                        # FIRST: generate API token (shown once; only its hash is stored)
brew services start agentic          # background service, loopback only (127.0.0.1:8471)
agentic serve --addr 0.0.0.0:8471    # instead, for LAN access from the Android client
```

Generate the token before starting the service: otherwise the server
generates one on first start and prints it into the service log file in
plain text.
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
./gradlew assembleDebug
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
  `agentic token` rotates it. Android encrypts the token with an
  AES-256-GCM key held in the Android Keystore before storing it in
  DataStore (plaintext from older installs is migrated and scrubbed;
  if the key is invalidated you re-pair — there is no plaintext fallback).
- No cloud, no telemetry. Barcode scanning uses the bundled ML Kit model,
  so it works on Play-services-free devices (at a cost of roughly 6 MB of
  native libraries in the APK); manual barcode entry always works.
  Optional ISBN metadata lookup (off by default) sends only the ISBN to
  Open Library, falling back to Google Books, and only prefills fields
  after you confirm.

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

CI (`.github/workflows/ci.yml`) runs gofmt, `go vet`, `go test -race`,
and Android unit tests + lint + `assembleDebug` (Gradle 8.9 / JDK 17,
matching `android/gradle/libs.versions.toml`; Go version read from
`server/go.mod`). Actions are pinned to full commit SHAs.

## Status and honesty

**Verified** (2026-12-16, in the build VM)
- Server: `gofmt`/`go vet`/`staticcheck` clean, `go test ./...` and
  `go test -race ./...` passing, live smoke test of the built binary
  (auth, CRUD, search, loans, export, backup/restore, clean shutdown).
- Android: `assembleDebug` **BUILD SUCCESSFUL** (debug APK ≈30.1 MB,
  both ABIs, unminified, bundled ML Kit model present), `lintDebug`
  0 errors / 47 warnings, and 43 unit tests passing when run directly
  on the JVM. The Gradle `testDebugUnitTest` task itself could not run
  in the VM (its forked test executors cannot connect back there), so
  that task still needs CI confirmation.

**Not yet verified — do not assume these work until tested**
- **Android on a device.** Nothing has run on a physical phone or
  emulator: visual layout, camera scanning, photo gallery, Keystore
  behaviour on real hardware, and live ISBN lookup are all unproven.
  `assembleRelease` (R8) was not run in the latest pass.
- **Homebrew formula on a Mac.** No Mac/Homebrew (and no Ruby for even a
  syntax check) was available; written to Homebrew conventions but
  unproven. It is HEAD-only until a release is tagged with a real
  sha256. The project is licensed under GPL-3.0 (see LICENSE).
- **CI on GitHub** results were not readable at time of writing; the
  workflow is updated (pinned actions, race tests, Android
  tests/lint/assemble) but its first green run is still to be confirmed.
- Offline *writes* on Android are not queued — browsing works offline from
  cache, changes need a connection. Deliberate and documented, not faked.

## Roadmap

- Confirm CI green (especially the Android unit-test task); device
  screenshots and on-device testing.
- Verify brew formula on macOS; tagged release with real sha256.
- Offline write queue; mDNS discovery for pairing.

## Licence

This project is licensed under the GNU General Public License v3.0
(GPL-3.0) — see the [LICENSE](LICENSE) file for the full text.
