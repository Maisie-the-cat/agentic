# App icon

The app icon on every platform is Cypher (lime jacket, sunglasses,
headset, laptop) from `cypher-lime-transparent.png`, the 1600×1600
transparent master artwork, centred on the slate `#2F3E46` used by
the web UI header.

Generated outputs (do not hand-edit; re-run the generator):

```sh
python3 tools/generate-icons.py            # uses the master above
python3 tools/generate-icons.py new.png    # replaces the master
```

Requires Pillow. The generator writes:

- **Android phone** — `android/app/src/main/res/`: adaptive icon
  (foreground/background/monochrome for themed icons) plus legacy
  and round mipmaps at mdpi–xxxhdpi. The manifest points
  `android:icon`/`android:roundIcon` at them.
- **Wear OS** — `android/wear/src/main/res/`: the same adaptive +
  legacy set with the artwork kept inside the circular safe zone.
  There is no Wear module in the build yet; when one is added it
  should use these resources (`@mipmap/ic_launcher`) as-is.
- **macOS** — `macos/Support/AppIcon.icns` and the
  `AppIcon.iconset/` PNGs it was built from (16–1024 px, rounded
  macOS shape on transparency). `macos/build-app.sh` copies the
  `.icns` into `Agentic.app/Contents/Resources/` and `Info.plist`
  names it via `CFBundleIconFile`.
- **Linux / Raspberry Pi** — `linux/data/icons/hicolor/<size>x<size>/apps/`
  PNGs (16–512 px) plus the scalable
  `linux/data/io.github.Maisie-the-cat.Agentic.svg` wrapper (SVG
  embedding the 256 px PNG, since the master is raster).
  `linux/packaging/package.sh` installs all of them into the
  hicolor theme; the `.desktop` file already names the icon.
- **Web UI** — `server/internal/api/assets/` (`favicon.ico`
  16/32/48, `favicon-32.png`, `apple-touch-icon.png` 180 px),
  embedded in the server binary with `go:embed` and served at
  `/favicon.ico`, `/favicon.png` and `/apple-touch-icon.png`.
- `play-store-512.png` here, for store listings.

The adaptive-icon foreground keeps the full artwork inside (phone)
or close to (Wear) the central safe zone, so circular and squircle
launcher masks do not crop the head; on the phone a circular mask
may just touch the feet/laptop edges.
