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
  offline cache (Room) with sync. Includes **`android/wear/`**, a Wear OS 3+
  companion (Compose for Wear OS): browse/search, item detail, loans and
  stats at a glance, a Tile, a watch-face complication and loan-due
  reminders. It shares the phone's applicationId/signing key so the phone
  can send its saved server settings to the watch over the Data Layer
  (Settings → Send to watch, explicit tap only); manual server/token entry
  on the watch also works standalone. See [`android/wear/README.md`](android/wear/README.md).
- **`macos/`** — native SwiftUI client for Apple silicon Macs (macOS 14+):
  dashboard with charts, browse/search, item detail/photos, add/edit/delete,
  categories/locations, loans, settings with dark mode, token in the
  Keychain. See [`macos/README.md`](macos/README.md).
- **`linux/`** — native GTK4/libadwaita client for Linux arm64
  (Raspberry Pi 5 first, any Debian/Ubuntu desktop): dashboard,
  browse/search, item detail/photos, add/edit/delete,
  categories/locations, loans, settings with dark mode, token in the
  system keyring (libsecret) with a documented 0600-file fallback.
  Packaged as an arm64 `.deb` + tarball. See
  [`linux/README.md`](linux/README.md).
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
- Statistics: totals, counts/value by category/location, by
  tag/format/platform/condition/purchase year, ratings, value
  aggregates, completeness (missing photos/locations/barcodes,
  duplicate barcodes), growth and loan detail — always scoped to
  what the requesting user may see.
- Household users: per-person tokens (member or read-only) alongside
  the original admin token, manageable from the Mac/Linux Settings
  screens (add, rotate, revoke, change role, delete; tokens shown
  once) or the server CLI. Items and locations are shared by
  default or private to their owner; private data is invisible to
  other members everywhere (lists, search, stats, sync, web UI).
- Delta sync API (`GET /api/v1/sync`): snapshot or cursor-based
  changes with delete tombstones and ETag revalidation, so offline
  clients do not need a full re-download.
- Read-only web UI at `/ui`, served by the server itself: sign in
  with the same token, browse/search items, loans and stats.
  Nothing can be changed from the browser.
- Export to JSON (categories, locations, tags, items and loans;
  photos are metadata-only in JSON — photo files travel in the tar
  backup, not the export) or CSV; transactional JSON import.
- Backup command: database only, or database + photos as a tarball.
  While serving, automatic backups run daily by default (retention
  7, each one restore-tested immediately), with an export reminder
  surfaced via `GET /api/v1/backup-status`.
- Android: barcode scanning (CameraX + ML Kit) to add or find items,
  including a batch mode for checking a shelf in one pass; offline
  browsing from cache via delta sync (snapshot first, then cursor
  changes with tombstones, falling back to full paging on older
  servers); duplicate finder with merge (refused when it would
  delete photos or an active loan); opt-in loan due-date reminder
  notifications; a stats dashboard (value, ratings, completeness,
  loans, growth); a device-local wishlist with manual price watch
  (prices are entered by hand — nothing is scraped, and it does not
  sync because the server has no wishlist table); JSON/CSV export
  sharing.
- Wear OS companion: read-only browse/search, item detail, loans with
  due/overdue labels, stats glance, Tile + complication, and loan-due
  reminder notifications (12-hourly check, once per day per set).
- macOS app: native SwiftUI (Apple silicon), dashboard/stats charts,
  browse/search/filter, item CRUD with photos, categories/locations,
  loans, admin JSON/CSV export, household-aware (member/read-only
  tokens respected, private items stay private), dark mode. No offline
  cache and no mDNS discovery yet; library importers are Android-only
  for now (below) and the Mac Import screen says so.
- Android importers (Settings → Import): Steam games (OpenID sign-in
  plus your Steam Web API key), Goodreads books (official CSV export;
  Goodreads retired its API for new developers), Discogs music
  collection (personal access token), Trakt public film/TV collection
  (free API client ID), and generic CSV. Re-running an import skips
  items already present (stable source tag per item); covers are
  fetched from the source CDN where available.

## Install the server on a Mac (Homebrew)

> **Honesty note:** the formula has not yet been verified on a real Mac —
> see [Status and honesty](#status-and-honesty). The Go code itself is
> tested; the packaging is the unproven part.

The formula has a stable stanza for **v0.1.0** (real archive
SHA-256), but v0.1.0 predates household users, delta sync and
automatic backups — **HEAD is current and recommended** until a new
tag is cut from current `main`, at which point `url`/`sha256` bump
together.
This repository is not named `homebrew-*`, so the short
`brew tap Maisie-the-cat/agentic` form cannot work (it would look for a
`homebrew-agentic` repo). Use the two-argument tap form with the explicit
public URL; `Formula/` at the repo root is a recognised tap layout.
No GitHub account or credentials are needed — the repository is public:

```sh
brew tap Maisie-the-cat/agentic https://github.com/Maisie-the-cat/agentic.git
brew install --HEAD Maisie-the-cat/agentic/agentic   # current main
# brew install Maisie-the-cat/agentic/agentic        # stable v0.1.0 (old)
```

(`brew install ./Formula/agentic.rb` is not used: current Homebrew loads
formulae from taps, not arbitrary file paths. All of this is unverified
until run on a real Mac.)

Then:

```sh
agentic token                        # FIRST: generate API token (shown once; only its hash is stored)
brew services start agentic          # background service, loopback only (127.0.0.1:8471)
agentic serve --addr 0.0.0.0:8471    # instead, for LAN access from the Android client
```

Generate the token before starting the service: otherwise the server
generates one on first start and prints it into the service error log
(`$(brew --prefix)/var/log/agentic-error.log`) in plain text.

The service's bind address is configurable: it is `AGENTIC_ADDR`
(default `127.0.0.1:8471`) in the generated launchd plist
(`~/Library/LaunchAgents/homebrew.mxcl.agentic.plist`). Edit it there
(e.g. to `0.0.0.0:8471` for LAN access) and `brew services restart
agentic`; the plist is regenerated on reinstall/upgrade, so reapply
the edit then. Service logs are
`$(brew --prefix)/var/log/agentic.log` and `agentic-error.log`;
launchd does not rotate them, so bound them with newsyslog or
truncate them while stopped (see the formula caveats).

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
./gradlew assembleDebug          # phone (:app) and watch (:wear) debug APKs
./gradlew :wear:assembleDebug    # watch only
```

On first launch the app searches your local network for the server
(mDNS/DNS-SD, see below) — tap a found server to fill in its address,
or type it manually (e.g. `http://192.168.1.10:8471`). Then enter the
token from `agentic token` and tap **Test connection**.

## Linux client (Raspberry Pi 5 / arm64)

Native GTK4/libadwaita app in `linux/` (Python + PyGObject, no
compiled code). Install the arm64 `.deb` from CI artifacts, or run
from source:

```sh
sudo apt install python3-gi gir1.2-gtk-4.0 gir1.2-adw-1 gir1.2-secret-1
cd linux
python3 -m unittest discover -s tests   # core unit tests
python3 -m agentic_linux                # run the app
./packaging/package.sh                  # build .deb + tarball into dist/
```

On first launch enter the server address (e.g.
`http://192.168.1.10:8471`) and the token from `agentic token`; the
token is verified, then stored in the system keyring when available
(otherwise a mode-0600 config file — the Settings screen says which).
Dashboard (including the export reminder), items, categories,
locations, loans, export and settings (including dark mode and
admin household management) mirror the server API; library importers remain
Android-only for now. **Not yet run on real Raspberry Pi hardware** —
full detail and the unverified list are in
[`linux/README.md`](linux/README.md).

## Mac client

Native SwiftUI app for Apple silicon (macOS 14+), in `macos/` as a
SwiftPM package (open the folder in Xcode, or build from the terminal):

```sh
cd macos
swift test          # core unit tests
./build-app.sh      # release arm64 build -> Agentic.app (ad-hoc signed)
open Agentic.app
```

On first launch enter the server address (e.g. `http://127.0.0.1:8471`
if the server runs on the same Mac, or its LAN address) and the token
from `agentic token`; the token is verified, then stored in the macOS
Keychain. Dashboard, items, categories, locations, loans, import/export
and settings (including dark mode and admin household management)
mirror the server API. Library
importers remain Android-only for now. Full detail, security notes and
the unverified list are in [`macos/README.md`](macos/README.md).

### Local-network discovery

When the server is bound to a non-loopback address (e.g.
`agentic serve --addr 0.0.0.0:8471`) it advertises itself over
mDNS/DNS-SD as `_agentic._tcp` (instance name `agentic on <hostname>`,
changeable with `--mdns-name`), and the Android setup screen lists
found servers by name, IP and port. The loopback-only default never
advertises, and neither does a hostname bind that resolves to
loopback: the decision uses the address actually bound, not the
configured string. `--mdns=false` (or `AGENTIC_MDNS=false`) disables
advertising even on a LAN bind; `--mdns` forces it on, which only
makes sense if the bind address is actually reachable from the LAN.
Discovery reveals only that a server exists, its name, address, port
and version — never the token, which you still paste manually.
Discovery itself is unauthenticated, as mDNS is: any device on the
LAN can advertise a fake `_agentic._tcp` service. Check the address
shown is your server's before entering your token — the token is
sent to whichever server you connect to.
Advertising is IPv4-only and implemented on Linux/macOS; on other
platforms (or if multicast is blocked) the server logs a warning and
manual address entry works as before. On Android 13+ the app may ask
for nearby-Wi-Fi permission to search; denying it leaves manual
entry fully working.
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
- No cloud, no telemetry. The one exception-shaped feature is
  opt-in local crash reporting (Android, off by default): crashes
  are pattern-scrubbed for recognised token/password/path shapes
  and queued on the phone, and only uploaded to your own server
  if you turn it on, where they are listed/deletable in the app's
  Crash reports section, scrubbed again server-side, and pruned
  after 90 days / beyond the newest 500. Scrubbing cannot catch
  every possible shape of personal data in an error message, so
  treat reports as potentially sensitive. Crash reports are never
  sent to a third party — only to your own server, and only if you
  turn the feature on.
- Barcode scanning uses the bundled ML Kit model, so it works on
  Play-services-free devices (at a cost of roughly 6 MB of native
  libraries in the APK); manual barcode entry always works.
- Optional ISBN metadata lookup (off by default) sends only the
  ISBN to Open Library, falling back to Google Books, and only
  prefills fields after you confirm.
- Library importers are user-triggered and talk only to their own
  service (Steam, Discogs, Trakt) with credentials you enter in the
  app. Those keys/tokens are encrypted with the Android Keystore on
  the device and are never sent to the agentic server. Steam sign-in
  is OpenID in the browser — the app never sees your Steam password,
  and the signed assertion is verified with Steam before the
  SteamID64 is stored. Goodreads and generic CSV imports read a file
  you pick; nothing is uploaded to Goodreads. Beyond these opt-in
  features: no cloud, no telemetry, no other third-party calls.

## Household users and the web UI

The original token is the **admin** token: it sees everything,
manages household users, and is the only token that may
export/import. Give each person their own token instead of sharing
the admin one:

```sh
agentic user add Ada                 # member token, shown once
agentic user add Reader --role readonly
agentic user list
agentic user rotate Ada              # new token; old one dies
agentic user remove Ada              # private data becomes admin-only
```

(Or use the admin-only `/api/v1/household/users` endpoints, or the
Household section in the Mac/Linux Settings screens.)
Members read/write **shared** items and locations plus their own
**private** ones (`"visibility": "private"` on create/update;
shared is the default, and all pre-household data is shared).
Private items/locations of another member are indistinguishable
from absent — 404s, omitted from lists/search/stats/sync, and a
shared item sitting in someone else's private location shows no
location. Read-only users cannot write at all. Deleting a user
never publishes their private data: it becomes admin-only private.

Open the read-only web UI at `/ui` in a browser (sign in with any
token; 12-hour HttpOnly, Secure, SameSite=Strict session cookie, same
visibility rules, no write actions). Sign-in requires HTTPS (for
example behind a TLS-terminating reverse proxy) or localhost:
plain-HTTP network login is refused so tokens and sessions are never
sent in cleartext.

## Data, export and backup

```sh
agentic backup ~/agentic-backup.tar.gz   # database + photos
agentic backup ~/agentic.db              # database only
agentic verify-backup ~/agentic-backup.tar.gz   # restore-test only
```

**Automatic backups** run while serving: daily by default into
`<data-dir>/backups` as `agentic-auto-<timestamp>.tar.gz`, keeping
the newest 7, each restore-tested immediately after writing (full
restore validation against a staging copy; live data untouched),
plus a weekly restore test of the newest backup. Configure with
`--backup-dir`, `--backup-interval` (a duration like `12h`, or
`off`), `--backup-retain`, or the `AGENTIC_BACKUP_*` environment
variables. Only files matching the automatic naming pattern are
ever pruned. `GET /api/v1/backup-status` reports the last backup /
restore-test / export times and due flags, including an **export
reminder** when no export has been recorded for 30 days
(`--export-reminder-days`); the server also logs a daily warning.
Point `--backup-dir` at another disk/NAS for real protection —
backups inside the data directory do not survive losing that disk.

Export in the app (Settings) or via `GET /api/v1/export?format=json|csv`.
JSON export is not a complete backup: it carries photo *metadata*
only, not the photo files (and importing it deletes existing photo
files — see the warning below). For a complete copy use the tar
backup above. The database is plain SQLite — you are never locked in.

> **Warning — JSON import deletes your photos.** `POST /api/v1/import`
> replaces the whole inventory transactionally, and because photo files
> are not embedded in JSON, it clears all photo records **and deletes
> the photo files from disk**. Take a tar backup first if you want the
> photos back.

Restore a backup (stop the server first):

```sh
brew services stop agentic           # or stop however you run it
agentic restore ~/agentic-backup.tar.gz            # refuses if data exists
agentic restore ~/agentic-backup.tar.gz --force    # replace existing data
brew services start agentic
```

Upgrading note: this version migrates the database to schema v3 on
first open (v2 merged case-fold-duplicate category/tag names and
clamped out-of-range prices; v3 only adds the crash_reports table
for opt-in crash reporting). Household users, visibility, the
delta-sync change log and web sessions are additive auxiliary
tables created on first serve without a schema-version bump, so
older backups still restore; note an older binary serving a newer
database would ignore visibility, so do not downgrade once private
items exist. Old binaries refuse a newer-schema
database, so take a
backup before upgrading. `agentic backup` requires an existing
data directory and creates nothing if it is missing; `agentic
token` does the same for an explicitly chosen directory
(`--data-dir`/`AGENTIC_DATA_DIR`), but with the default directory
it initialises a fresh install, so the token-before-first-service
flow above works. Restore refuses home/root/symlinked/non-agentic
directories even with `--force`, and a lock file prevents restoring
while the server is running.

The backup is staged and validated before anything is moved. With
`--force` the previous data directory is renamed aside to
`<data-dir>.pre-restore-<timestamp>` — never deleted — so you can undo
by moving it back. The API token from the backup applies after a
restore (the token hash is in the database), so re-pair clients if it
differs. `agentic backup` refuses to overwrite an existing file.

## Development

```sh
cd server && go vet ./... && go test ./...
```

CI (`.github/workflows/ci.yml`, pinned runner images —
`ubuntu-24.04`/`macos-15`, never floating `*-latest` labels) runs
gofmt, `go vet`, staticcheck,
govulncheck and `go test -race` for the server; Android unit tests +
lint + `assembleDebug` and instrumented-test compilation
(`compileDebugAndroidTestKotlin`; no `androidTest` sources exist yet,
so nothing runs on an emulator) in one Gradle invocation, plus the
release/R8 build (`assembleRelease`); a Linux arm64 job that
unit-tests, smoke-tests under Xvfb and packages the `.deb`; a
macOS app job that runs
`swift test` and builds the SwiftUI app for arm64 (bundling and
ad-hoc signing `Agentic.app`); and a macOS job that runs the
server tests on macOS, taps the checkout, `brew install --HEAD`s the
formula, runs `brew test` and smoke-tests `brew services`. On pull
requests only the jobs whose inputs changed run (server changes run
every client job too, since they are API-contract changes; docs-only
changes run a Markdown link check), and the release build is
**unsigned**: the signing keystore secrets are only exposed
on pushes to `main` (and, in the release workflow, on a version
tag), never to unreviewed PR code; there is no manual CI trigger.
On those trusted events the release APK is
signed (when the secrets are configured), verified with `apksigner`
and uploaded as a workflow artifact (30-day retention — an artifact,
not a release channel). CodeQL (`.github/workflows/codeql.yml`,
Go + Kotlin + Python + Actions + Swift, weekly too; the Swift job
needs a macOS runner and is excluded from the release gate like the
other macOS jobs) and Dependabot (`.github/dependabot.yml`:
gomod for the server and for the CI Go tools in `.github/go-tools/`,
Gradle, GitHub Actions, pip for the Linux build backend) cover
security/dependency updates. The docs job also checks Markdown
anchors and that every workflow action/runner stays pinned
(`tools/check_docs.py`); external-link liveness is not checked. Gradle
9.9.4 / JDK 17, matching `android/gradle/libs.versions.toml`, with the
wrapper distribution checksum pinned in
`gradle-wrapper.properties`; Go version read from `server/go.mod`
(currently 1.26.12). Actions are pinned to full commit SHAs. The
macOS job is deliberately not `continue-on-error` and should not be
a required branch-protection check until it has a track record —
GitHub macOS runners have been cancelled for this account before.
Pending dependency upgrades (AGP/Kotlin/Gradle/OkHttp and friends)
are tracked in [`docs/DEPENDENCY-UPGRADES.md`](docs/DEPENDENCY-UPGRADES.md);
Dependabot proposals carry a 7-day cooldown (security updates
exempt), and `.github/workflows/gradle-locks.yml` is a manual,
artifact-only workflow that generates full Gradle locks +
verification metadata on a runner for human review and commit
(it never commits generated checksums itself).

**Releases** (`.github/workflows/release.yml`): pushing a version
tag `vMAJOR.MINOR.PATCH` (optional `-prerelease` suffix) first runs
CI and CodeQL directly, pinned to that tag, and waits for that run
to pass (macOS CI jobs excluded — cancelled runners; see below.
SonarCloud is not part of the gate: it is not configured in this
repo, so a release does not claim a Sonar pass), then runs the
same server/Android/Linux/Mac test bars as CI, builds the **signed**
phone+Wear APKs (failing if the signing secrets are absent — a
release is never silently unsigned; `versionName`/`versionCode` come
from the tag, with a prerelease's code below its final's),
cross-compiles server tarballs for macOS/Linux/Windows (amd64+arm64
where applicable, version stamped via `-ldflags`), packages the
Linux arm64 `.deb` and the macOS `Agentic.app` zip (ad-hoc signed,
not notarised; if the macOS runner is cancelled before assignment
the release still publishes without the Mac zip and the release
notes say so — a real Mac build failure still blocks it), writes a CycloneDX
SBOM (Go modules direct+indirect and the Android artifacts from
the committed Gradle lockfiles — debug configurations only,
licences `NOASSERTION`, limits stated in the file) and a plain
provenance record, `SHA256SUMS`, and Sigstore-signed GitHub
attestations (`actions/attest`: SLSA build provenance + SBOM
attestation over the exact uploaded bytes; verify with
`gh attestation verify <file> --repo Maisie-the-cat/agentic`;
attestation failure blocks publishing, and the path is unverified
until the first real tag runs it), and creates or updates the
GitHub Release for the tag. Only the highest stable tag is marked
`--latest`, so re-running an old tag cannot move that pointer
backwards; releases are serialised across tags. There is no manual
dispatch trigger (a dispatch-supplied tag flowing into the gate
checkouts is a cache-poisoning vector); re-running a tag's workflow
run refreshes its assets, and a fixed pipeline ships with a new tag.
The first tagged release, v0.1.0, predates this pipeline and contains
only the phone APK, server tarballs and checksums.

## Status and honesty

**Verified** (historical snapshot: 2026-12-16, in the build VM.
This list describes the code as it was that day; it does not cover
anything changed since, and the current state of `main` is whatever
CI last reported, not this section)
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
- **Android on a device.** The phone client has been run on
  Samuel's device (2026-12-30); what remains unproven is visual layout, camera scanning, photo gallery, Keystore
  behaviour on real hardware, live ISBN lookup, and mDNS discovery
  against a real LAN/server are all unproven.
  `assembleRelease` (R8) is built in CI — unsigned on PRs, signed
  and uploaded as an artifact on pushes to `main`/tags when the
  signing secrets are configured — but a green build (signed or
  not) proves only that the APK builds, not that it runs or that
  the signed artifact installs and upgrades cleanly on a phone.
- **Wear OS companion on a watch.** The `android/wear` module is
  compile/unit-test/lint-verified only; nothing has run on watch
  hardware or a Wear OS emulator yet. Round-screen layout, watch
  keyboard entry, Data Layer settings delivery from a paired phone,
  Tile/complication rendering and reminder notifications are all
  unproven until tried on a real watch.
- **Homebrew formula on a Mac.** Written to Homebrew conventions but
  unproven on real hardware. CI now has a macOS job that installs the
  formula `--HEAD` and smoke-tests `brew services`; until that job has
  run green, treat the formula as untested. The stable stanza is
  v0.1.0 (real archive SHA-256) and is old; HEAD is current.
- **CI on GitHub.** CI, CodeQL and SonarCloud run green on `main`
  (2026-12-30); the recurring gap is GitHub macOS runners being
  cancelled before assignment for this account, which leaves the
  macOS jobs unverified on those runs rather than failed.
- Offline *writes* on Android are not queued — browsing works offline from
  cache, changes need a connection. Deliberate and documented, not faked.

## Roadmap

- Device screenshots and on-device testing (server sync, Mac, Pi,
  watch); verify the brew formula on a real Mac and cut a release
  tag from current `main` so the formula's stable stanza stops
  being the old v0.1.0.
- Offline write queue.
- Opt-in local crash reporting is built (Android queue + scrubbing,
  server `/api/v1/crash-reports`, reports section in the app;
  off by default, your server only) — what remains is on-device
  verification of a real crash, queue upload and the reports UI.
- Production-use suggestions not yet built: TLS or a
  documented reverse-proxy recipe for use beyond a trusted LAN;
  audit log of changes; item history/undo; barcode lookup
  for non-book media; label printing (QR codes for shelves/boxes);
  Android home-screen widget; Letterboxd
  importer; Prometheus metrics endpoint
  alongside /health.

## Licence

This project is licensed under the GNU General Public License v3.0
(GPL-3.0) — see the [LICENSE](LICENSE) file for the full text.

**Unresolved:** the implemented licence metadata says
`GPL-3.0-only` — the Homebrew formula, `linux/pyproject.toml`, the
Linux package copyright file, SPDX headers in newer server files,
and the release SBOM all record it that way — but whether the
project is GPL-3.0-only or GPL-3.0-or-later has not been decided.
The LICENSE file is the plain GPLv3 text, which does not by itself
settle that question. Samuel to decide; until then `GPL-3.0-only`
in the metadata is the implemented placeholder for that decision,
not a settled fact, and no document here should be read as deciding
it.
