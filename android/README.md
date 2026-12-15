# Agentic Inventory — Android client

A calm, shelf-like Android app for cataloguing things you own — books, DVDs,
games — against your own self-hosted inventory server. Kotlin + Jetpack
Compose + Material 3, minSdk 26, targetSdk 35.

## What it does

- **Pairing / setup** — enter your server address (e.g.
  `http://192.168.1.10:8471`) and Bearer token, test the connection
  (`GET /api/v1/health`), then sync.
- **Library** — cover grid or list, search (title/creator/tag/barcode/ISBN/
  platform/format), category filter chips, "on loan" filter, sorting
  (title, recent, creator, rating, value), pull-to-refresh.
- **Item detail** — cover photo, all metadata, rating, tags, loan status with
  lend / mark-returned, edit, delete (with confirmation).
- **Add / edit** — every field in the contract, category & location pickers,
  condition picker, star rating, tag editor, cover photo via the system photo
  picker, inline ISBN/barcode checksum warnings.
- **Scan** — CameraX + ML Kit barcode scanning (EAN-13/8, UPC-A/E, Code 128,
  QR). A known code opens the item; an unknown code pre-fills a new item
  (ISBN filled automatically for book barcodes). Manual entry always works.
- **Loans** — everything currently out, who has it, due dates, one-tap return.
- **Stats** — totals, purchase value, by-category / by-location bars.
- **Settings** — server/token, theme (system/light/dark), category & location
  management (add with colour / delete), JSON & CSV export via share sheet.
- **Offline** — items, categories and locations are cached in Room. The
  library stays browsable and searchable offline with a visible banner;
  stats fall back to cache-computed numbers, labelled as such.

## Honest limitations (read this)

- **Not yet compiled or run.** This source was written without a JDK/Android
  SDK available; it has been syntax- and API-reviewed by hand but **not**
  built, and no screen has been seen running. Expect the first CI/local
  build to surface small errors (imports, a Compose API nuance). Treat
  everything below as "implemented in source", not "verified working".
- **No Gradle wrapper jar.** `gradle/wrapper/gradle-wrapper.properties` is
  present (Gradle 8.9) but `gradle-wrapper.jar` cannot be generated without a
  Gradle install. Generate it once (below) or let Android Studio do it; CI
  should use `gradle/actions/setup-gradle` until the jar is committed.
- **Writes need a connection.** Offline write queueing is a roadmap item and
  is *not* faked: add/edit/delete/lend/return/photo-upload fail with a clear
  message when the server is unreachable.
- **Token storage** is DataStore Preferences in app-private storage, not
  encrypted. Fine on a non-rooted phone; Keystore-backed encryption is a
  roadmap item.
- **Cleartext HTTP is allowed** (`network_security_config.xml`) because the
  server is typically on your LAN without a TLS cert. The token then travels
  in cleartext on that network. Use `https://` (reverse proxy / VPN /
  Tailscale) if the server is reachable beyond your home.
- **ML Kit barcode scanning** uses Google's on-device model; on devices
  without Google Play services it may not work — manual entry is the
  fallback. (The bundled-model variant would avoid Play services at the cost
  of APK size; not chosen here.)
- **Currency** is not in the API contract, so prices render in the device
  locale's currency.
- Clearing a field in edit sends it as *absent* (nulls are omitted), so the
  server may keep the old value depending on its PUT semantics.

### Contract assumptions (server was built in parallel)

Where the contract didn't pin a shape, the client assumes:

- `POST /items/{id}/photos` multipart field name is **`file`**, response is
  `{"id": …, "item_id": …}`.
- `GET /tags` returns `[{"name","count"}]` **or** `["name", …]` — both parse.
- `POST /items/{id}/loan` body: `{"borrower","due_at","notes"}`; dates are
  `YYYY-MM-DD` (date-times also display fine).
- Category/location create/update bodies mirror their GET shapes minus `id`.
- `GET /loans?active=true` items may include `item_title`; if absent, the
  title is looked up from the local cache.

## Building

### Android Studio (easiest)

1. Open the `android/` folder in Android Studio (Ladybug or newer).
2. Let it sync; if prompted about the missing wrapper, accept generating it.
3. Run on a device/emulator (API 26+). A physical device on the same Wi-Fi
   as the server is the realistic test for a LAN address.

### Command line

```sh
# One-time: generate the wrapper jar (needs any Gradle 8.9+ install,
# or use setup-gradle in CI).
gradle wrapper --gradle-version 8.9

./gradlew :app:assembleDebug        # APK: app/build/outputs/apk/debug/
./gradlew :app:testDebugUnitTest    # unit tests
./gradlew :app:installDebug         # install on a connected device
```

Requires JDK 17 and Android SDK platform 35.

### Versions

AGP 8.7.3 · Gradle 8.9 · Kotlin 2.0.21 (Compose compiler plugin) ·
Compose BOM 2024.12.01 (Material 3 1.3.x) · Room 2.6.1 · Retrofit 2.11 +
OkHttp 4.12 + kotlinx.serialization 1.7.3 · Coil 2.7 · CameraX 1.4.1 ·
ML Kit barcode-scanning 17.3.0. All pinned in `gradle/libs.versions.toml`.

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
    repository/           InventoryRepository (sync, writes), SettingsRepository
  ui/
    theme/Theme.kt        Palette, type scale, design tokens
    components/           Cards, photo, badges, offline banner, empty states
    screens/              Setup, Library, Detail, Edit, Scan, Loans, Stats,
                          Settings, Categories/Locations
  viewmodels/             One ViewModel per area; StateFlow UI state
  util/                   Price/date formatting, ISBN/barcode checksums
app/src/test/              DTO parsing, repository (fake API/DAOs),
                          formatting, barcode validation, library filtering
```

Manual dependency injection (an `AppContainer`) instead of Hilt: fewer
moving parts, faster builds, easy to follow.

## Roadmap (not implemented)

Offline write queue with conflict handling · encrypted token storage ·
bundled ML Kit model for Play-services-free devices · photo gallery with
multiple photos per item (upload/delete of individual photos is in the data
layer; the UI manages the cover) · location parent picker in the UI ·
barcode metadata lookup (title prefill from ISBN).
