# Agentic — Wear OS companion

A read-only glance at your inventory from a Wear OS 3+ watch
(API 30+): stats and next loan due on the home screen, browse /
search, item detail, loans with due/overdue labels, stats by
category/location, a Tile, a watch-face complication, and
loan-due reminder notifications. Kotlin + Compose for Wear OS
(`androidx.wear.compose:compose-material` 1.4.0).

Writes stay on the phone: there is no add/edit/lend/return on the
watch. A watch is for checking where something is and what is due
back, not for cataloguing.

## Connecting

Two ways, both ending in the same Keystore-encrypted token store
on the watch (AES-256-GCM, mirroring the phone app):

1. **From the phone (easiest)** — install the watch app, then on
   the phone open **Settings → Wear OS watch → Send to watch**.
   The phone sends its *saved* server address and token as an
   ephemeral Wearable message (not a persisted DataItem, so the
   token does not sit in the Data Layer store on either device).
   This only happens when you tap the button; settings are never
   synced automatically, because the payload contains the Bearer
   token. The watch must be connected and accepts a send only
   when it is fresh (within 15 minutes) and not a replay of an
   earlier one, so a stale send cannot overwrite settings changed
   on the watch since. **Settings → Get from phone** on the watch
   still reads (and deletes) a legacy DataItem left by an older
   phone version. Delivery requires the same `applicationId`
   and signing key on phone and watch, which is why this module
   shares both with `:app` and CI signs both APKs with the same
   secrets.
2. **Manually on the watch** — **Settings** in the watch app:
   type the server address (e.g. a LAN IP; port 8471 is assumed
   for `http://`) and the token from `agentic token`, then
   **Save & test** (health plus an authenticated call, so a wrong
   token fails the test). The app is standalone, so this works
   with no phone app present at all.

If the Keystore key is lost (e.g. a restore onto a new watch),
the token decrypts to empty and the app returns to setup instead
of failing every request.

## Glance surfaces

- **Tile** ("Agentic loans") — total items, loans out / overdue,
  next due title and label; tap opens the app.
- **Complication** (short + long text) — e.g. `3 out · 1 overdue`.
- **Loan reminders** — a WorkManager check every 12 hours (network
  required) refreshes the tile/complication snapshot and posts
  one summary notification if anything is overdue or due within
  3 days, at most once per day per reminder set. Notification
  permission is requested on first configured launch (API 33+);
  denying it leaves the tile, complication and in-app due dates
  working.

The tile and complication never do network I/O themselves: they
render the last snapshot written by the app or the reminder
worker (counts and next-due title/borrower only, never the
token), refreshed hourly by the system and immediately after
every successful fetch. The snapshot is pinned to the server it
came from, and every tile/complication request re-checks it
against the settings as they are at that moment: changing
server/token (on the watch or sent from the phone) or forgetting
the server clears it and requests an immediate re-render rather
than showing the previous server's numbers until the hourly
refresh, and settings emptied without a save/clear (DataStore
corruption, Keystore key loss) or a pre-identity snapshot from an
old install likewise read as set-up. A configured server with no
snapshot fetched for it yet reads as "Refresh", not as an empty
library. One honest bound: Wear OS may keep showing its last
rendered tile until it chooses to re-render despite the refresh
request — that window is the platform's, and every identity-change
path requests the refresh immediately to keep it as short as
possible. The reminder worker retries only transient failures
(network/429/5xx), not a rejected token or other permanent
errors.

## Networking / security notes

- Read-only `GET`s only: `health`, `items` (search, 50 at a
  time), `items/{id}`, `loans?active=true`, `stats`.
- Built on `HttpURLConnection` + kotlinx.serialization rather
  than Retrofit/OkHttp (a glance client does not need them).
  Requests only ever go to the configured origin, **redirects are
  never followed** (so the Bearer token cannot be forwarded to
  another origin), and response bodies are capped at 4 MiB.
- Cleartext HTTP is permitted by the network-security config for
  the same reason as the phone: the LAN server address is
  user-typed and cannot be pinned in XML, and the scoping above
  is enforced in code. The token still travels in cleartext to an
  `http://` server — a watch roams, so prefer `https://` (reverse
  proxy / VPN / Tailscale) beyond a trusted LAN. Note the watch
  must be able to reach the server itself (its own Wi-Fi, or
  tethered through the phone); a LAN-only server is unreachable
  when you are out, and the app says so instead of showing stale
  data as live (the tile/complication snapshot is the only
  offline surface, and it is labelled by its content, not
  presented as a live fetch).
- Backups/device transfer exclude all app data, as on the phone.

## Building

```sh
cd android
./gradlew :wear:assembleDebug          # debug APK
./gradlew :wear:testDebugUnitTest      # JVM unit tests
./gradlew :wear:lintDebug
./gradlew :wear:assembleRelease        # R8; signed iff the
                                       # ANDROID_KEYSTORE_* env
                                       # vars are set (same as :app)
```

CI's Android job builds, tests and lints both modules in one
Gradle invocation (unqualified task names), and on trusted events
signs and uploads both release APKs. The release workflow ships
`agentic-<tag>-wear.apk` alongside the phone APK.

## Honest limitations

- **Not yet run on watch hardware or a Wear OS emulator.** The
  module is compile/unit-test/lint-verified only (see the commit /
  CI run that added it). Round-screen layout, the system keyboard
  for server/token/search entry, Data Layer delivery from a real
  paired phone, tile/complication rendering on a real watch face,
  WorkManager timing and notification permission behaviour are
  all unverified until Samuel tries it on a watch.
- Browse/search shows the first 50 matches; there is no paging,
  category/location filter, or photo display on the watch.
- Item detail is fetched when opened from Loans; from Browse it
  shows the list payload (which carries the same fields the watch
  displays).
- No offline item cache: without a reachable server, only the
  tile/complication snapshot is available.
- Wear OS 2 watches (API < 30) are not supported.
