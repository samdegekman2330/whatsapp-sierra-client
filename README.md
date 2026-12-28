# WhatsApp Sierra

An unofficial, local WhatsApp client for **macOS Sierra 10.12.6** (x86_64),
built for old Macs that can no longer run the official desktop app.

Everything runs locally in one `.app` bundle on the Mac: a native Cocoa GUI
plus a static Go core ([hypermeow](https://github.com/polymorfa/hypermeow)
for messaging, [meowcaller](https://github.com/purpshell/meowcaller) for
calls). **No bridge, no server, no backend of your own.** The client pairs
as a separate linked device via QR code, exactly like WhatsApp Web.

> **Not affiliated with WhatsApp or Meta.** WhatsApp is a trademark of
> Meta Platforms, Inc. This is an independent, unofficial client. Use at
> your own risk; unofficial clients can break or get accounts restricted.
>
> Built with the help of Muse (Meta AI). That does not make this project
> affiliated with, endorsed by, or sponsored by Meta either.

## Features

- QR pairing as a linked device; session stored locally in
  `~/Library/Application Support/WhatsApp Sierra/` (0600 permissions)
- History sync, live messages, reactions, media thumbnails + viewer
- Sending text and attachments (image/video/document)
- Group chats with sender names, pinned/archived/muted state sync
- 1:1 audio **and video** calls (H.264 via VideoToolbox), mic/speaker/camera
  selection in the menu bar and Settings
- Full macOS menu bar (About, Settings, File, Edit, View, Chat, Call,
  Window, Help)
- English UI by default, built-in Dutch (Nederlands) option in
  Settings / View → Language, persisted across restarts
- Muse (`@bot`) chat support, including WASA-encrypted sending and a
  "Muse is bezig" typing overlay

## Requirements

- macOS Sierra 10.12.6, x86_64 (tested on a MacBook Pro Mid 2010)
- A phone with WhatsApp to scan the pairing QR code
- To build: Go 1.26 (any host OS for the core) and Xcode Command Line
  Tools on the Sierra Mac itself for the GUI (clang 9 / SDK 10.12)

## Building

Modern Go officially requires macOS 10.13+, but the runtime works on
Sierra. The one real blocker is `crypto/x509` linking
`SecTrustEvaluateWithError` (10.14+); `patches/` replaces it via a Go
build overlay with the legacy `SecTrustEvaluate` API.

```sh
# 1. Build the core + bundle skeleton (any machine with Go 1.26)
./build-app.sh

# 2. Compile the GUI on the Sierra Mac and drop it into the bundle
clang -O2 -mmacosx-version-min=10.12 -fobjc-arc \
  -framework Cocoa -framework AVFoundation -framework CoreMedia \
  -framework CoreVideo -framework VideoToolbox -framework CoreAudio \
  -framework AudioToolbox -framework QuartzCore \
  gui/main.m -o "dist/WhatsApp Sierra.app/Contents/MacOS/WhatsAppSierra"
```

Then copy `dist/WhatsApp Sierra.app` to the Mac and open it. Scan the QR
code with WhatsApp on your phone: **Settings → Linked devices → Link a
device**.

Environment knobs: `WA_SIERRA_MOCK=1` runs the GUI against a mock core
(no pairing), `WA_SIERRA_DEBUG=1` enables stderr debug logging in the
core (QR payloads are never logged).

## Layout

```
core/     Go core: messaging, calls, attachments, cache (JSON-lines IPC)
gui/      Native Cocoa GUI (Objective-C, Sierra SDK)
patches/  Sierra x509 overlay for Go's crypto/x509
```

The GUI starts `wacore --real` as a helper inside the bundle and talks
JSON-lines over stdin/stdout. To the user it is one app.

## License

GPL-3.0-or-later, see [LICENSE](LICENSE). This is required for binary
compatibility: the call stack links
[libsignal-protocol-go](https://github.com/polymorfa/libsignal-protocol-go)
(GPL-3.0) via hypermeow (MPL-2.0). See [NOTICE](NOTICE) and
[third_party/](third_party/) for all dependency licenses.
