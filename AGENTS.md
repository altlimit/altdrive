# AGENTS.md

Guidance for AI agents and contributors working in `altdrive`.

## What this is

**AltDrive** (`github.com/altlimit/altdrive`) — an open-source (MIT), single-binary peer-to-peer
folder sharing and virtual drive mounting app in **Go** + **Wails v3** (Vue 3 / TypeScript UI)
with a zero-CGo `-tags headless` CLI/server mode.

- **Free & Open Source P2P Core:** Ed25519 device identities, mutual TLS 1.3 authentication,
  direct LAN/WAN QUIC streaming (`quic-go`), STUN reflexive endpoint discovery
  (`stun.cloudflare.com:3478`), LAN UDP multicast discovery, sparse 256 KiB LRU block cache,
  sequential read-ahead, live `fsnotify` push invalidation, and cross-platform mounts (Linux
  pure-Go `/dev/fuse`, zero-driver WebDAV loopback, OS mount adapters).
- **Optional AltEngine Cloud Integration:** Seamless E2EE fallback over **AltEngine Channels
  Binary Streams** (`/v1/channel/:instance/streams`, mutual TLS 1.3 + `yamux` inside binary WS
  frames — the relay never sees plaintext) and client-side AES-256-GCM encrypted backups via
  **AltEngine Blob** (`/v1/blob/:instance`).

## Definition of done — every change, unasked

A change is not done until every applicable item below passes and its real pass/fail counts are
reported:

1. **Go backend (`cmd/`, `internal/`) changed → tests & race detector green:**
   - Add unit/integration tests covering both happy paths and refusals/edge cases (e.g. path
     traversal, unauthorized peer rejection, read-only enforcement, E2EE confidentiality).
   - Run `go vet -tags headless ./...` and `go test -tags headless -race -count=1 ./...`.
   - Run `make cross-build` (`linux/amd64`, `darwin/arm64`, `windows/amd64`) when touching
     platform-tagged code (`internal/mount/`, `internal/ui/`, `internal/transport/`).
2. **Frontend (`frontend/`) changed → typecheck & bundle green:**
   - Run `cd frontend && npm run build` (`vue-tsc --noEmit && vite build`).
   - Keep WCAG 2.1 Level AA accessibility intact (semantic HTML, keyboard focus visibility,
     `<label>` associations, `aria-live` status banners, sufficient contrast).
3. **Security review** for anything touching `internal/identity`, `internal/transport`,
   `internal/host`, or `internal/cloud`:
   - Verify mutual Ed25519 TLS 1.3 key pinning is never weakened.
   - Verify `internal/host` strictly confines every path and symlink inside `RootDir`.
   - Verify relay & Blob paths NEVER send plaintext bytes to AltEngine or any third party.
   - Verify secrets/API keys are never logged, committed, or returned unmasked to the UI.
4. **Published surfaces & local playground kept in step:**
   - Update `README.md`, `Makefile`, and `.vscode/tasks.json` when CLI flags, commands, or build
     steps change.
5. **Commit only when green:**
   - Check `git status` and stage only your own files (never commit `.playground/`, `dist/`,
     `internal/ui/dist/`, `frontend/node_modules/`, or `device.key`).
   - Commit on `main` only after all tests and builds pass.
   - Pushing to `main` triggers `.github/workflows/release.yaml`, which runs tests, builds
     cross-platform binaries with provenance attestations, and publishes a GitHub release
     installable via `alt install altlimit/altdrive`.

## Non-negotiable engineering rules

### Strict filesystem confinement on the host
Every path coming over the wire from a remote peer is untrusted input. `internal/host` must
clean paths, reject `..` traversal, and verify resolved symlinks stay strictly inside `rootAbs`
before opening, stating, creating, renaming, truncating, or deleting any file.

### Zero-knowledge relay and cloud storage
AltEngine (`ChannelStream` relay and `Blob` storage) is an untrusted transport/storage plane for
user files. All relayed streams MUST run inside mutual-Ed25519 TLS 1.3 (`internal/transport/relay.go`),
and all Blob chunks MUST be encrypted client-side with authenticated encryption (`AES-256-GCM` /
`XChaCha20-Poly1305`) before upload (`internal/cloud/`).

### Headless server compatibility (`-tags headless`)
Never import Wails v3 or CGo GUI libraries outside `//go:build !headless` files (`internal/ui/`).
Headless Linux server builds must always compile cleanly with `CGO_ENABLED=0 go build -tags headless`.

### Clean teardown and bounded resources
Every mount, listener, watcher, and stream must terminate cleanly on context cancellation or
`Daemon.Shutdown()`. Never leave orphaned FUSE mounts, unbounded caches, or goroutine leaks —
always verify with `go test -race`.

## Layout

```text
cmd/altdrive/        Single-binary entrypoint (Wails v3 desktop UI default + CLI subcommands)
internal/identity/   Ed25519 device keys, mutual TLS 1.3 certs, signed altdrive://pair/... tickets
internal/pairing/    LAN UDP multicast discovery beacons
internal/transport/  MuxConn: LAN/WAN QUIC (quic-go), STUN, and E2EE AltEngine ChannelStream relay
internal/protocol/   Compact binary RPC + range-streaming wire framing
internal/host/       Sandboxed local folder exporter + fsnotify live watcher
internal/vfs/        Sparse 256 KiB LRU block cache, sequential read-ahead, live invalidation
internal/mount/      OS adapters: Linux /dev/fuse, cross-platform WebDAV loopback, macOS/Windows hooks
internal/cloud/      Optional AltEngine ChannelStream & E2EE Blob (R2) client
internal/daemon/     Stateful share/mount manager, config.json persistence, boot auto-mount loop
internal/service/    Native OS boot service installer (systemd / launchd / Windows schtasks)
internal/ui/         Wails v3 bound DriveService + tray/window shell (!headless) & headless stub
frontend/            Vue 3 + TypeScript + Vite SPA (builds into internal/ui/dist, gitignored)
scripts/             Local playground bootstrap scripts
.vscode/tasks.json   One-click local P2P & AltEngine relay testing tasks
.github/workflows/   CI and automated release on push to main
```

## Commands

```bash
make test             # go test -tags headless -race -v ./...
make frontend         # cd frontend && npm install && npm run build
make build-headless   # CGO_ENABLED=0 static CLI/server binary
make build-desktop    # Build Vue 3 frontend + Wails v3 desktop binary
make cross-build      # Static binaries for linux/amd64, darwin/arm64, windows/amd64
```
