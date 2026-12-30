# agentic for Mac

Native macOS SwiftUI client for the [agentic server](../README.md),
built for Apple silicon (arm64). It talks to the same REST API
(`/api/v1`, see [`docs/API.md`](../docs/API.md)) as the Android app:
your data stays on your own server, on your own network.

Requires **macOS 14 or later** (NavigationSplitView, Swift Charts,
modern file importer/exporter).

## What it does

- **Connect** to a server by address + API token. The token is
  verified against `GET /api/v1/me` before anything is saved, then
  stored in the **macOS Keychain** (this device only, when unlocked)
  — never in preferences or a file. Only the server address is kept
  in `UserDefaults`. `agentic token` on the server prints a token;
  `agentic serve --addr 0.0.0.0:8471` makes the server reachable
  over your LAN (loopback `http://127.0.0.1:8471` works too, e.g.
  when the server runs on the same Mac via Homebrew).
- **Dashboard** — totals, value, loans (with overdue), ratings,
  photos, shared/private split, items-by-category and added-by-month
  charts, breakdowns by location/creator/tag/format/platform/
  condition/purchase year, completeness gaps, and backup/export
  reminders from `GET /api/v1/backup-status`.
- **Items** — full-text search (debounced), category/location/
  on-loan filters, title/created/updated sorting, paged loading.
  Detail view with photo gallery, tags, notes, purchase info and
  loan state.
- **Add / edit / delete items** (member and admin tokens; read-only
  household tokens see a read-only app). Editing sends the full
  replacement the API requires, with `expected_updated_at` so a
  concurrent edit conflicts instead of being silently overwritten,
  and only sends `visibility` when it changed (only the owner/admin
  may change it). Prices are edited as decimal amounts and stored
  as integer cents; the currency symbol follows your Mac's locale
  because the server records cents without a currency.
- **Photos** — add JPEG/PNG/GIF/WebP photos from Finder, view them
  (fetched with the bearer token and cached in memory), delete them.
- **Categories & locations** — create/edit both; locations nest
  (`Living room › Shelf 2`) with private/shared visibility.
  Category deletion (and location force-delete) is admin-only,
  matching the server.
- **Loans** — lend from an item, see what's out / overdue / returned,
  mark returned. Long loan histories page in explicitly (500 at a
  time) rather than truncating silently.
- **Import** — the library importers (Steam, Goodreads, Discogs,
  Trakt, generic CSV) currently live in the **Android app**
  (Settings → Import) against the same server; anything imported
  there appears here. They are not ported yet, and the Import screen
  says so. It does offer the admin-only JSON/CSV **export** download.
  JSON import is deliberately not offered: it replaces all data and
  deletes photo files (see `docs/API.md`).
- **Settings** — appearance (System / Light / **Dark**), server
  connection and token management (disconnect, forget token),
  signed-in identity, household management (admin: add, rotate,
  revoke, change role, delete; tokens shown once), backup/export
  status including the export reminder.

Keyboard: ⌘1–⌘5 switch sections, ⌘N new item, ⌘R refresh.

## Security notes

- Plain HTTP + bearer token, exactly like the Android client: use a
  trusted LAN or Tailscale, never expose the server to the internet.
- The app bundle's `Info.plist` sets `NSAllowsLocalNetworking` so ATS
  permits the LAN HTTP server while still blocking arbitrary internet
  HTTP. A server on a public hostname over plain HTTP will be refused
  by ATS — put it behind HTTPS if you need that.
- Lists render bounded (first 1000 categories/locations/household
  users, with a note when there are more; item/loan paging stops at
  5000 loaded rows and on duplicate-only pages instead of looping).
- Server responses are size-capped while streaming (32 MiB JSON,
  10 MiB per photo matching the server cap, 128 MiB export), redirects
  are only followed within the connected origin so the token cannot
  be redirected to another host, and decoded lists are de-duplicated
  and count-checked — a malformed server gets an error message, not
  unbounded memory use or a crash. Photos are downsampled to display
  size and held in a bounded in-memory cache.
- The app is not sandboxed. Local builds are ad-hoc signed; there is
  no Developer ID / notarisation yet, so Gatekeeper will warn when
  the `.app` is copied to another Mac (right-click → Open, or build
  it there).

## Build & run

SwiftPM package, no Xcode project to keep in sync. Open this folder
in Xcode to develop, or from the terminal:

```sh
cd macos
swift build                 # debug build (host architecture)
swift test                  # AgenticCore unit tests
./build-app.sh              # release arm64 build -> ./Agentic.app
open Agentic.app
```

`build-app.sh` builds `--arch arm64`, wraps the executable with
`Support/Info.plist` into `Agentic.app`, verifies the architecture
with `lipo`, and ad-hoc signs it.

## Layout

```
Package.swift
Sources/AgenticCore/    Models, APIClient, KeychainStore, formatting
                        (Foundation/Security only, unit-tested)
Sources/AgenticMac/     SwiftUI app (dashboard, items, detail/editor,
                        categories, locations, loans, import, settings)
Tests/AgenticCoreTests/ Decoding, encoding, money/URL/tag/date tests
Support/Info.plist      Bundle metadata + ATS local-networking exception
build-app.sh            .app bundling script
```

## Honesty / unverified

This app was written without a Mac available to compile or run it;
the first real compile is the `macOS app (SwiftUI, arm64)` CI job
(`swift build` + `swift test` + an arm64 release build and bundle
check on a macOS runner). Until that job is green and someone has
run the app against a real server on a real Mac, treat every screen
as unproven: layout, Keychain behaviour under ad-hoc signing, the
local-network permission prompt, and photo import all need that
first real run. There is no offline cache (unlike Android) — the
Mac app needs the server reachable — and no mDNS discovery yet;
type the address once and it is remembered.
