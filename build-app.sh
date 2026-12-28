#!/bin/sh
# Build the WhatsApp Sierra core + .app bundle skeleton.
# The GUI binary must be compiled on the Sierra Mac itself (see README).
# Usage: ./build-app.sh   (GO=/path/to/go to override the Go binary)
set -eu
cd "$(dirname "$0")"
GO="${GO:-go}"
export GOTOOLCHAIN=local

# Generate the Sierra x509 overlay with absolute paths for this machine.
GOROOT="$("$GO" env GOROOT)"
ROOT="$(pwd)"
cat > patches/overlay.generated.json <<EOF
{"Replace": {"$GOROOT/src/crypto/x509/internal/macos/security.go": "$ROOT/patches/security_sierra126.go", "$GOROOT/src/crypto/x509/internal/macos/security.s": "$ROOT/patches/security_sierra.s"}}
EOF

echo "== wacore (static Go, darwin/amd64, Sierra x509 overlay)"
(cd core && CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 \
  "$GO" build -trimpath -overlay ../patches/overlay.generated.json -o wacore-darwin .)

APP="dist/WhatsApp Sierra.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp gui/Info.plist "$APP/Contents/Info.plist"
cp gui/assets/AppIcon.icns "$APP/Contents/Resources/"
# Optional: drop avatar-working.mp4 into gui/assets/ for the animated
# Muse typing overlay; without it the overlay shows text only.
[ -f gui/assets/avatar-working.mp4 ] && cp gui/assets/avatar-working.mp4 "$APP/Contents/Resources/" || true
cp core/wacore-darwin "$APP/Contents/MacOS/wacore"
chmod +x "$APP/Contents/MacOS/wacore"
echo "Bundle skeleton ready: $APP"
echo "Now compile the GUI on the Sierra Mac (see README) into Contents/MacOS/WhatsAppSierra"
