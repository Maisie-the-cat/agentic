#!/bin/sh
# Build Agentic.app (Apple silicon, arm64) from the SwiftPM package.
#
#   ./build-app.sh            # release build -> ./Agentic.app
#   ARCH=arm64 ./build-app.sh # explicit (the default)
#
# The bundle is ad-hoc code-signed (`codesign -s -`) so it runs on
# the machine that built it and the Keychain item has a stable
# identity. It is NOT notarised and has no Developer ID: Gatekeeper
# will warn on other Macs (right-click > Open, or build it there).
# There is no Apple Developer account behind this project yet; when
# there is, sign with that identity and notarise instead.
set -eu
cd "$(dirname "$0")"

ARCH="${ARCH:-arm64}"
CONFIG="${CONFIG:-release}"

swift build -c "$CONFIG" --arch "$ARCH"
BIN_DIR="$(swift build -c "$CONFIG" --arch "$ARCH" --show-bin-path)"

APP="Agentic.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BIN_DIR/AgenticMac" "$APP/Contents/MacOS/AgenticMac"
cp Support/Info.plist "$APP/Contents/Info.plist"
# Release builds stamp the tag version (AGENTIC_VERSION=v1.2.3 or
# 1.2.3); local builds keep the plist placeholder.
if [ -n "${AGENTIC_VERSION:-}" ]; then
  V="${AGENTIC_VERSION#v}"
  /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $V" "$APP/Contents/Info.plist"
  /usr/libexec/PlistBuddy -c "Set :CFBundleVersion $V" "$APP/Contents/Info.plist"
fi
cp Support/AppIcon.icns "$APP/Contents/Resources/AppIcon.icns"
# Licence notice travels with the bundle (implemented metadata
# GPL-3.0-only; only-vs-or-later open, see README "Licence").
[ -f ../LICENSE ] && cp ../LICENSE "$APP/Contents/Resources/LICENSE" || true
[ -f ../README.md ] && cp ../README.md "$APP/Contents/Resources/README.md" || true

# Verify we really produced the architecture we claim.
file "$APP/Contents/MacOS/AgenticMac"
lipo -archs "$APP/Contents/MacOS/AgenticMac" | grep -qw "$ARCH"

codesign --force --sign - "$APP"
echo "Built $APP ($ARCH, $CONFIG). Run it with: open $APP"
