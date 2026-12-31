# Agentic Inventory — Android client

A calm, shelf-like Android app for cataloguing things you own — books, DVDs,
games — against your own self-hosted inventory server. Kotlin + Jetpack
Compose + Material 3, minSdk 26, targetSdk 35.

## Wear OS companion

`wear/` is a separate Wear OS 3+ module (same applicationId and signing
key as this app, for Data Layer delivery): read-only browse/search, item
detail, loans, stats, a Tile, a complication and loan-due reminders.
Settings → **Send to watch** below hands the saved server address and
token to the watch when tapped (never automatically); manual entry on
the watch also works. Full detail and the unverified-on-hardware list:
[`wear/README.md`](wear/README.md).

## What it does

- **Pairing / setup** — enter your server address (e.g.
  `http://192.168.1.10:8471`) and Bearer token, test the connection
  (health **plus** an authenticated call, so a wrong token fails the
  test), then sync.
- **Library** — cover grid or list, search (title/creator/tag/barcode/ISBN/
  platform/format), category filter chips, "on loan" filter, sorting
  (title, recent, creator, rating, value), pull-to-refresh.
- **Item detail** — photo gallery (swipeable pager plus thumbnail grid;
  multiple photos per item: add from gallery or camera, delete
  individually, choose the cover shown in the library), all metadata,
  rating, tags, loan status with lend / mark-returned, edit, delete
  (with confirmation).
- **Add / edit** — every field in the contract, category & location pickers,
  condition picker, star rating, tag editor, cover photo via the system photo
  picker, inline ISBN/barcode checksum warnings.
- **Scan** — CameraX + ML Kit barcode scanning (EAN-13/8, UPC-A/E, Code 128,
  QR) with the **bundled** ML Kit model
  (`com.google.mlkit:barcode-scanning`), so scanning works on devices
  without Google Play services. A known code opens the item; an unknown
  code pre-fills a new item (ISBN filled automatically for book
  barcodes). If the library can't be checked (offline), the app says so
  instead of offering to add a duplicate. Manual entry always works.
- **ISBN lookup (opt-in, off by default)** — when enabled in Settings,
  adding a book by ISBN sends the ISBN (only the ISBN) to Open Library,
  falling back to Google Books, and offers title/author/publisher/year/
  cover as a suggestion you confirm. It never overwrites fields you have
  typed, and does nothing when offline.
- **Loans** — everything currently out, who has it, due dates (overdue /
  due soon called out), one-tap return, and opt-in due-date reminder
  notifications (inexact alarms 3 days before and on the due date,
  with a one-off catch-up if that moment was missed; rescheduled
  after reboot/timezone change and whenever the library changes;
  needs the Android 13+ notification permission, and a loan returned
  since scheduling does not notify).
- **Batch scan** — scan a shelf in one pass; each code is checked
  against the library (ISBN-10/13 equivalents count once), new codes
  queue up to add, and a code that could not be checked is shown as
  an error, never as new.
- **Wishlist** — device-local list with target/current prices entered
  by hand; at-or-below target is flagged. The server has no wishlist
  table, so it does not sync, and no shop is scraped.
- **Duplicate finder** (Wishlist tab → Duplicates) — groups by shared
  equivalent barcode/ISBN or same title+creator; merge keeps the
  chosen record, fills blanks, unions tags, keeps notes, then deletes
  the duplicates. Merge is refused when a duplicate has photos or an
  active loan, because deleting it would cascade-delete them.
- **Stats** — dashboard: totals/value, by category/location/tag/
  format/platform/condition/creator/purchase year, ratings, value
  aggregates, completeness (including duplicate barcodes), loan
  detail and growth; cache-computed and labelled when offline.
- **Settings** — server/token, theme (dark by default, light, follow system), ISBN-lookup
  opt-in, app-lock opt-in (below), category & location management (add/rename with colour,
  nested locations with a parent picker that prevents cycles, delete
  with an explicit force option when in use), JSON & CSV export via
  share sheet.
- **App lock (opt-in, off by default)** — when enabled in Settings,
  opening the app, and returning to it after a chosen background
  timeout (immediately / 1 minute / 5 minutes; 1 minute is the
  default), requires `BiometricPrompt` authentication with
  `BIOMETRIC_WEAK | DEVICE_CREDENTIAL`: fingerprint or face, or the
  screen-lock PIN/pattern/password as fallback. Turning it on first
  runs the prompt, so you prove you can get back in before it is
  persisted, and it cannot be turned on at all when the device has
  no biometric enrolled and no screen lock — Settings explains what
  to set up and links to Android's security settings instead.
  Turning it off also requires a successful prompt. The lock fails
  closed: if enrolment is removed after enabling, or authentication
  is temporarily unavailable, there is no "continue" bypass — enrol
  a screen lock/biometric in Android Settings and unlock with it.
  If the device can no longer authenticate at all, clearing the
  app's data and re-pairing with the server token is the last
  resort. While locked, the inventory is not composed at all —
  no sync, screen refresh, image loading or data collection runs
  behind the lock screen (navigation and half-typed edits survive
  via saved state; transient screen state may reset) — and while
  the setting is on the window is flagged secure (`FLAG_SECURE`,
  set from the first frame), so screenshots and the recents
  thumbnail are blocked. Split-screen is deliberately not disabled
  (that would break foldable/tablet use): entering it while you are
  actively using the app does not lock, but time spent with this
  app's pane visible yet unfocused counts against the same timeout
  and the lock then engages on its own — the inventory does not sit
  readable in an unfocused pane indefinitely. With "Immediately"
  that means losing focus in split-screen locks at once; the
  biometric prompt is not thrown over the other app — it appears
  when you tap this pane again.
- **Offline** — items, categories and locations are cached in Room. The
  library stays browsable and searchable offline with a visible banner;
  stats fall back to cache-computed numbers, labelled as such. Sync
  uses the server delta API (snapshot, then cursor changes with
  tombstones; the cursor is scoped to the configured server and only
  advances after changes are applied), falling back to full paged
  sync against an older server without `/sync`.

## Honest limitations (read this)

- **Compiled, unit-tested and linted; not yet seen on a device.** As of
  2026-12-16 the app builds with `assembleDebug` (debug APK
  ≈30.1 MB, both ABIs, unminified), passes its 43 JVM
  unit tests, and passes Android lint with 0 errors / 47 warnings
  (newer dependency versions exist, and cleartext is permitted by
  design — see below). CI now also builds `assembleRelease` (R8,
  unsigned — no signing config) and compiles the instrumented-test
  source set (`compileDebugAndroidTestKotlin`; there are no
  `androidTest` sources yet, so nothing runs on an emulator). Those
  CI jobs run green, but CI proves only that it builds, not that it
  runs. Samuel has run the phone client on his device (2026-12-30);
  camera scanning, the photo pager, Keystore behaviour and live
  server sync on real hardware remain unverified.
- **Writes need a connection.** Offline write queueing is a roadmap item and
  is *not* faked: add/edit/delete/lend/return/photo-upload fail with a clear
  message when the server is unreachable.
- **Token storage is Keystore-encrypted.** The Bearer token is encrypted
  with AES-256-GCM using a key generated in the Android Keystore
  (hardware-backed where the device supports it); DataStore holds only
  the ciphertext. This uses the Keystore cipher directly rather than
  `androidx.security:security-crypto` (EncryptedSharedPreferences),
  which Google has deprecated. A plaintext token from earlier versions
  is migrated (encrypted, then the plaintext copy deleted) on first
  read; there is no plaintext fallback. If the Keystore key is lost or
  invalidated (e.g. restoring onto a new phone), the token cannot be
  decrypted, is cleared, and the app returns to setup asking you to
  re-pair — it does not crash. Backups/transfers exclude app data
  entirely (`data_extraction_rules.xml`).
- **Cleartext HTTP is allowed** (`network_security_config.xml`) because the
  server is typically on your LAN without a TLS cert. The token then travels
  in cleartext on that network. Use `https://` (reverse proxy / VPN /
  Tailscale) if the server is reachable beyond your home. The token is
  only ever attached to requests to your configured server (including
  photo loads); it is never sent to the ISBN lookup services.
- **Bundled ML Kit model** (`com.google.mlkit:barcode-scanning`, not the
  Play-services-delivered variant) so scanning works without Google Play
  services. Trade-off: APK size — the bundled native library plus
  models are ~5.9 MB uncompressed for arm64 (~9.3 MB across both ABIs
  in the ≈30.1 MB debug APK above; a release/R8 build will be smaller).
  The APK is built for `arm64-v8a` + `armeabi-v7a` only; remove the
  `abiFilters` in `app/build.gradle.kts` for an x86_64 emulator.
- **Cover choice is device-local.** The server has no cover/order
  concept (the library cover is the first photo), so "set as cover" is
  stored on this phone only and does not sync to other clients.
- **App lock is a UI gate, not encryption.** It stops someone holding
  your unlocked phone from opening the inventory; it does not encrypt
  the Room cache beyond Android's app sandbox/file-based encryption,
  and no CryptoObject is involved, so Class 2 ("weak") biometrics
  such as many face-unlock implementations are accepted. It has not
  been run on a physical device yet (see above): prompt behaviour,
  the device-credential fallback and the background-timeout timing
  are compile/lint-verified only. On Android 8/8.1 (API 26–27) the
  platform prompt and its PIN fallback do not exist, so there the
  lock is fingerprint-only and cannot be enabled without an enrolled
  fingerprint. The "Immediately" timeout also re-locks when returning
  from system screens the app itself opened (photo picker, share
  sheet) — that is what immediate means; pick 1 or 5 minutes if that
  annoys (in split-screen, "Immediately" likewise locks when this
  app's pane loses focus). The inventory UI, its sync/refresh
  effects and background connectivity-recovery sync do not run
  while locked; sync happens when you unlock. Split-screen focus/
  multi-resume behaviour varies by device and is unverified on
  hardware, like the rest of the prompt behaviour above.
- **Currency** is not in the API contract, so prices render in the device
  locale's currency.
- Clearing a field in edit sends it as *absent* (nulls are omitted). The
  server's `PUT /items/{id}` is a full replacement, so an absent field
  becomes empty/null server-side — clearing a field does clear it. (This
  was checked against the server code; it is not a merge/PATCH.)

### Contract (checked against the server)

These were assumptions while the server was built in parallel; they have
since been checked against `docs/API.md` and the server source:

- `POST /items/{id}/photos` multipart field name is **`file`** — matches.
- `GET /tags` returns `[{"id","name","count"}]` — the client parses that
  exact shape (typed DTO, no speculative fallbacks).
- `POST /items/{id}/loan` body: `{"borrower","due_at","notes"}` — matches;
  `due_at` is `YYYY-MM-DD` or RFC 3339.
- Category/location create/update bodies mirror their GET shapes minus
  `id`/`created_at` — matches.
- `category_name`, `location_name` and `item_title` are always present
  (possibly empty) — the DTOs model them as non-null strings defaulting
  to `""`, and the UI treats blank as absent.
- Category `color` is validated server-side as hex-or-empty
  (`#rgb`/`#rrggbb`/`#aarrggbb`); the client only ever sends a hex
  colour matching that shape (from its colour choices, or a valid
  colour read back on rename) or omits it — never anything else.
- Export `tags` entries carry `count` (items using the tag), as does
  `GET /tags`; the client's `TagDto` parses it. There is no import UI
  in the app (see Roadmap), so nothing here sends tags back.
- Item list `sort` on the server is only `title|created|updated`; the
  app's extra sort orders (creator/rating/value) are applied client-side
  over the Room cache, not sent to the server.

## Building

### Android Studio (easiest)

1. Open the `android/` folder in Android Studio (Ladybug or newer).
2. Let it sync (the Gradle wrapper is included).
3. Run on a device/emulator (API 26+). A physical device on the same Wi-Fi
   as the server is the realistic test for a LAN address.

### Command line

```sh
./gradlew :app:assembleDebug        # APK: app/build/outputs/apk/debug/
./gradlew :app:assembleRelease      # R8-minified, resource-shrunk (unsigned; also run in CI)
./gradlew :app:testDebugUnitTest    # unit tests
./gradlew :app:lintDebug            # lint (also run in CI)
./gradlew :app:installDebug         # install on a connected device
```

Requires JDK 17 and Android SDK platform 37.0 (build-tools 36.0.0);
compileSdk is 37, targetSdk stays 35. The
Gradle wrapper (9.9.4) is included, so CI can use `./gradlew` directly.
CI (`.github/workflows/ci.yml`) runs unit tests, lint, `assembleDebug`,
`assembleRelease` (R8, unsigned) and `compileDebugAndroidTestKotlin`;
CodeQL analyses the Kotlin via a manual-build job
(`.github/workflows/codeql.yml`), and Dependabot watches the Gradle
dependencies weekly. None of that substitutes for running on a device.

### Versions

AGP 9.4.1 (built-in Kotlin; no `org.jetbrains.kotlin.android` plugin) ·
Gradle 9.9.4 · Kotlin 2.4.21 (Compose compiler plugin; held below 2.4.30
because CodeQL rejects Kotlin 2.5.0) · KSP 2.3.16 ·
Compose BOM 2024.12.01 (Material 3 1.3.x) · Room 2.8.5 · Retrofit 2.11 +
OkHttp 4.12 + kotlinx.serialization 1.13.0 · Coil 2.7 · CameraX 1.4.1 ·
androidx.biometric 1.4.0 (app lock) ·
ML Kit barcode-scanning 17.3.0 (bundled model). All pinned in
`gradle/libs.versions.toml`, with lockfiles regenerated for this stack.
compileSdk 37 is required by core-ktx 1.20 / navigation-compose 2.10;
targetSdk stays 35, so runtime behaviour on devices is unchanged by
the compileSdk bump alone. Not yet verified on a real device.

Retrofit was chosen over Ktor: its interface style maps 1:1 onto the REST
contract, and the kotlinx-serialization converter shares one `Json` config
with the DTOs and tests.

## Pairing with your server

1. Start the server and note its address and token.
2. In the app: **Test connection**, then **Save and open my library**.
3. The app syncs everything (paged, 500 at a time) into the local cache and
   re-syncs on launch, pull-to-refresh, and after server changes in Settings.

## Design notes

"Calm shelf" palette, defined as tokens in `ui/theme/Theme.kt`:

- Light: warm cream `#F7F2E9` background, deep teal `#175E63` primary, sage
  `#7FA88F` secondary, warm amber `#C98F4E` for ratings/highlights.
- Dark: warm near-black `#101613` (not pure black — softer contrast), muted
  teal/sage, cream text.
- Category colours from the server appear as an accent stripe on item cards
  and a dot on category chips.
- Large readable type (body 17sp, titles 22–30sp), generous 16–24dp spacing,
  20dp rounded cards, 48dp+ touch targets, content descriptions on cards,
  badges, stars and icon buttons.

## Architecture

```
app/src/main/java/com/agentic/inventory/
  MainActivity.kt          Application (manual DI, Coil auth), nav graph
  data/
    api/InventoryApi.kt    Retrofit interface, ApiProvider, error mapping
    dto/Dtos.kt           Wire DTOs for the /api/v1 contract
    db/Database.kt        Room entities/DAOs (offline cache)
    metadata/             Opt-in ISBN lookup (Open Library / Google Books)
    repository/           InventoryRepository (sync, writes),
                          SettingsRepository (Keystore-encrypted token)
  ui/
    theme/Theme.kt        Palette, type scale, design tokens
    components/           Cards, photo, badges, offline banner, empty states
    screens/              Setup, Library, Detail, Edit, Scan, Loans, Stats,
                          Settings, Categories/Locations
  viewmodels/             One ViewModel per area; StateFlow UI state
  security/               Opt-in biometric app lock (prompt, session,
                          lock screen); gate itself is in MainActivity
  util/                   Price/date formatting, ISBN/barcode checksums
app/src/test/              DTO parsing, repository (fake API/DAOs),
                          formatting, barcode validation, library filtering,
                          token crypto, ISBN lookup parsing, location cycles
```

Manual dependency injection (an `AppContainer`) instead of Hilt: fewer
moving parts, faster builds, easy to follow.

## Roadmap (not implemented)

Offline write queue with conflict handling · server-side cover photo
(needs an API field; cover choice is device-local for now) · import UI
(export exists; import is destructive and stays a server-side operation
for now) · dependency upgrades (AGP 9 / Compose BOM 2026) as a verified
separate change.
