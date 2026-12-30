# agentic for Linux (GTK4 / libadwaita, Raspberry Pi 5 first)

Native Linux client for the agentic home-inventory server, built for a
Raspberry Pi 5 running 64-bit Raspberry Pi OS (arm64) and equally at
home on any Debian/Ubuntu desktop with GTK 4.8+ and libadwaita 1.2+.

**Stack choice:** Python 3.11+ with PyGObject (GTK4 + libadwaita),
standard library only for HTTP/JSON. Rust + gtk4-rs was considered;
Python was chosen because PyGObject is in the Raspberry Pi OS archive
(`python3-gi`), needs no compilation on the Pi or in CI, and the core
(API client, config, formatting) is unit-testable without a display.
There is no compiled code in the package — "native" here means a real
GTK4/libadwaita desktop app using the distro toolkit, not Electron or
a web view.

## What it does

- Connect to your server (address + token, verified before saving).
- Dashboard: totals, value, loans/overdue, completeness, rating,
  by-category / by-location / by-format / by-tag / top-creator
  breakdowns, and the backup/export reminder from
  `GET /api/v1/backup-status` (also on Import / Export and Settings).
- Items: full-text search, category/location/loan-state filters, sort,
  paging, detail view with photos (view, upload, delete).
- Add / edit / delete items (all fields, tags, rating, price,
  visibility; optimistic-concurrency `expected_updated_at` on edit).
- Categories and nested locations: add / edit / delete.
- Loans: lend, mark returned, active/all list, overdue flags.
- Settings: server, token, appearance (follow system / light / dark),
  and household management for the admin token (add, rotate, revoke,
  change role, delete; tokens shown once).
- Export JSON/CSV (admin token). Library importers (Steam, Goodreads,
  Discogs, Trakt, CSV) are **Android-only for now** — the Import /
  Export screen says so; imported data appears here immediately since
  every client shares the same server.
- Read-only household tokens can browse; write actions are refused
  with an explanation.

Reference lists over 20,000 rows are refused with an error rather
than silently truncated; rendered lists are capped with a note.

No offline cache and no mDNS discovery yet (type the address, e.g.
`http://192.168.1.10:8471`); the server must be reachable.

## Install on a Raspberry Pi 5

From the CI artifact or a release `.deb` (arm64; releases after
v0.1.0 include `agentic-v<version>-linux-arm64.deb`):

```sh
sudo apt install ./agentic-v0.2.0-linux-arm64.deb
agentic-linux        # or launch "agentic" from the desktop menu
```

The package depends on `python3`, `python3-gi`, `gir1.2-gtk-4.0`,
`gir1.2-adw-1` and `gir1.2-gdkpixbuf-2.0`, and recommends
`gir1.2-secret-1`. A `.tar.gz` with the
same `/usr` tree is built alongside for manual installs. An AppImage
was considered and rejected: bundling GTK4/libadwaita/PyGObject is
fragile, while Raspberry Pi OS already ships them.

From source (any Linux):

```sh
sudo apt install python3-gi gir1.2-gtk-4.0 gir1.2-adw-1 gir1.2-gdkpixbuf-2.0 gir1.2-secret-1
cd linux
python3 -m agentic_linux
```

## Token storage — read this

The token is stored in the **Secret Service keyring via libsecret**
(GNOME Keyring / KWallet) when `gir1.2-secret-1` is installed and a
keyring answers. If that is unavailable, it falls back to
`~/.config/agentic-linux/config.json`, created mode **0600** in a
0700 directory; the Settings screen states which one is in use. The
fallback protects the token from other local users, not from anything
already running as you — install `gnome-keyring` if your desktop does
not already provide a Secret Service. The server address and
appearance (not secret) always live in that config file. "Forget
token" clears both stores.

As with the other clients, plain HTTP on your LAN means the token is
only as safe as your network; use HTTPS (reverse proxy) or a VPN for
anything beyond a trusted home network.

## Develop / test / package

```sh
cd linux
python3 -m unittest discover -s tests -v   # core tests, no display needed
python3 -m agentic_linux --version
xvfb-run python3 -m agentic_linux --smoke-test   # builds the window headlessly
./packaging/package.sh                     # .deb + .tar.gz into dist/
```

CI (`.github/workflows/ci.yml`, job `linux-app`) runs on a GitHub
`ubuntu-24.04-arm` runner: installs the GTK stack, runs the unit
tests, smoke-tests window construction under Xvfb, builds the arm64
`.deb` and tarball, verifies the package architecture with
`dpkg-deb`, and uploads both as artifacts.

## Unverified

- **Real Raspberry Pi 5 hardware.** Nothing here has run on a Pi: not
  Raspberry Pi OS's GTK/libadwaita builds, not its desktop/keyring
  setup, not performance or HiDPI on Pi displays. CI arm64 Ubuntu is
  the closest proxy, and it only proves tests + window construction +
  packaging.
- A live server round-trip from this client (the API shapes mirror
  `docs/API.md` and the Mac client, and are unit-tested against a
  fake transport).
- libsecret against a real GNOME Keyring/KWallet session; the
  0600-file fallback is unit-tested, the keyring path is not.
- Photo rendering of every format the server accepts (whatever
  GdkPixbuf can decode should work).
