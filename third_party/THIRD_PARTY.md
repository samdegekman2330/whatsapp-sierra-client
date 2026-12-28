# Third-party dependencies

Dependencies are **not vendored**; they are fetched by the Go toolchain
(`go mod download`) at the exact versions pinned in `core/go.mod` /
`core/go.sum`. Each module ships its own license file in the module
cache. Direct dependencies:

| Module | License |
|---|---|
| github.com/polymorfa/hypermeow (whatsmeow fork) | MPL-2.0, MIT additions |
| github.com/purpshell/meowcaller | MIT |
| modernc.org/sqlite | BSD-3-Clause (SQLite itself: public domain) |
| google.golang.org/protobuf | BSD-3-Clause |

Notable transitive dependencies:

| Module | License |
|---|---|
| github.com/polymorfa/libsignal-protocol-go | **GPL-3.0** |
| go.mau.fi/util | MPL-2.0 |
| github.com/pion/* (datachannel, dtls, sctp, transport, opus, …) | MIT |
| github.com/rs/zerolog | MIT |
| github.com/coder/websocket | ISC |
| github.com/cloudflare/circl | BSD-3-Clause |
| golang.org/x/{crypto,net,sync,sys,text,exp} | BSD-3-Clause |
| modernc.org/{libc,mathutil,memory,…} | BSD-3-Clause |
| github.com/hajimehoshi/go-mp3 | Apache-2.0 |
| github.com/google/uuid | BSD-3-Clause |

Because libsignal-protocol-go is GPL-3.0 and is linked into the core
binary, distributed binaries of this project must be offered under
GPL-3.0-or-later with corresponding source. MPL-2.0, MIT, BSD and
Apache-2.0 components are all compatible with that.

Full MPL-2.0 and meowcaller MIT texts are in this directory. The
GPL-3.0 text is the project `LICENSE` at the repository root.
