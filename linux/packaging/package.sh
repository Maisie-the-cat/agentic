#!/bin/sh
# Build a .deb and a .tar.gz of the Linux client into linux/dist/.
# The .deb Architecture is the build machine's dpkg architecture, so
# the arm64 CI job (and a Raspberry Pi 5) produce an arm64 package;
# the payload itself is Python + distro GTK, no compiled code.
# An AppImage was considered and rejected: bundling GTK4/libadwaita/
# PyGObject reliably is fragile, while Raspberry Pi OS already ships
# them — a .deb depending on the distro packages is the native route.
set -eu
cd "$(dirname "$0")/.."
VERSION="$(sed -n 's/^version = "\(.*\)"/\1/p' pyproject.toml | head -1)"
ARCH="$(dpkg --print-architecture 2>/dev/null || uname -m)"
case "$ARCH" in aarch64) ARCH=arm64 ;; x86_64) ARCH=amd64 ;; esac
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
ROOT="$STAGE/root"
mkdir -p "$ROOT/usr/lib/agentic-linux" "$ROOT/usr/bin" \
  "$ROOT/usr/share/applications" \
  "$ROOT/usr/share/icons/hicolor/scalable/apps" \
  "$ROOT/usr/share/doc/agentic-linux" "$ROOT/DEBIAN"
cp -r agentic_linux "$ROOT/usr/lib/agentic-linux/"
find "$ROOT" -name __pycache__ -type d -exec rm -rf {} + 2>/dev/null || true
install -m 0755 packaging/agentic-linux "$ROOT/usr/bin/agentic-linux"
install -m 0644 data/io.github.Maisie-the-cat.Agentic.desktop \
  "$ROOT/usr/share/applications/"
install -m 0644 data/io.github.Maisie-the-cat.Agentic.svg \
  "$ROOT/usr/share/icons/hicolor/scalable/apps/"
install -m 0644 README.md "$ROOT/usr/share/doc/agentic-linux/"
cat > "$ROOT/DEBIAN/control" <<CONTROL
Package: agentic-linux
Version: $VERSION
Section: utils
Priority: optional
Architecture: $ARCH
Depends: python3 (>= 3.11), python3-gi, gir1.2-gtk-4.0, gir1.2-adw-1
Recommends: gir1.2-secret-1
Maintainer: Samuel Thornhill <samuelthornhill@gmail.com>
Description: Native GTK4 client for the agentic home inventory server
 Browse, search and edit your inventory, manage categories, locations
 and loans, and view dashboard statistics from a Raspberry Pi 5 or any
 arm64/amd64 Linux desktop. Talks to your own agentic server over the
 LAN; the token is stored in the system keyring when available.
CONTROL
# Normalise permissions (build umask must not leak into the package).
find "$ROOT" -type d -exec chmod 0755 {} +
find "$ROOT" -type f -exec chmod a+r {} +
mkdir -p dist
DEB="dist/agentic-linux_${VERSION}_${ARCH}.deb"
dpkg-deb --root-owner-group --build "$ROOT" "$DEB"
# Tarball: same /usr tree plus the README, for manual installs.
mkdir -p "$STAGE/tarball"
cp -r "$ROOT/usr" "$STAGE/tarball/"
cp README.md "$STAGE/tarball/"
tar -czf "dist/agentic-linux_${VERSION}_${ARCH}.tar.gz" \
  -C "$STAGE/tarball" .
echo "built $DEB and dist/agentic-linux_${VERSION}_${ARCH}.tar.gz"
