# AltDrive

**Open-source, single-binary P2P folder sharing & virtual drive mounting in Go + Wails v3 — by AltEngine.**

Share any folder on Windows, macOS, or Linux, send a cryptographically signed pairing ticket (`altdrive://pair/...`), and mount it on any other machine as a native local folder or drive letter—streamed on demand over end-to-end encrypted QUIC P2P with automatic fallback to **AltEngine Channels Binary Streams** when corporate firewalls or symmetric NAT block direct UDP.

## Features

- **Zero-Account Free P2P Sharing:** Ed25519 device identities, mutual TLS 1.3 authentication, LAN/WAN QUIC multiplexed streams (`quic-go`), and STUN reflexive endpoint discovery (`stun.cloudflare.com:3478`).
- **On-Demand Streaming VFS:** Never downloads whole folders upfront. Uses a bounded 256 KiB LRU block cache, sequential read-ahead prefetching, and live `fsnotify` push invalidation.
- **Cross-Platform Native Mounting:**
  - **Linux:** Native pure-Go `/dev/fuse` mount (`hanwen/go-fuse/v2`, zero CGo).
  - **macOS & Windows:** Zero-driver loopback mounting + pluggable native OS adapters.
- **Single Binary (Desktop UI + Headless Server):**
  - Desktop builds embed a **Wails v3** native system tray & **Vue 3 + TypeScript** dashboard (`frontend/`).
  - Server/NAS builds compile with `-tags headless` (`CGO_ENABLED=0`) so no GTK4/WebKitGTK libraries are needed on headless Linux servers.
- **Optional AltEngine Cloud Relay & E2EE Backups (BYO-Key / Paid):**
  - **Relay Fallback:** Transparently tunnels E2EE TLS 1.3 + `yamux` over AltEngine's new `POST /v1/channel/:instance/streams` binary WebSocket relay (`ChannelStream` DO)—AltEngine never sees plaintext bytes.
  - **Zero-Knowledge Backups:** Client-side AES-256-GCM chunk upload/download via AltEngine Blob (`R2` presigned URLs, zero egress fees).

## Quick Start (CLI / Headless)

```bash
# Build the zero-CGo headless binary
make build-headless

# On Machine A (Host): share a folder
./dist/altdrive-headless share --name Photos ~/Pictures

# On Machine B (Client): paste the ticket and mount as a regular folder
./dist/altdrive-headless mount "altdrive://pair/..." ~/Drives/Photos
```

### Optional: Connect AltEngine Relay & Backup

```bash
./dist/altdrive-headless cloud \
  --url https://api.altengine.net \
  --api-key ae_... \
  --channel drive-relay \
  --blob drive-backups
```

## Desktop UI (Wails v3 + Vue 3)

```bash
make build-desktop
./dist/altdrive
```

## Local VS Code Testing Playground

Open either `altdrive/` or the parent `altengine/` workspace in VS Code and press `Ctrl+Shift+P` → **Tasks: Run Task**:

1. **Direct P2P Test:**
   - Run **`AltDrive: 1. Share Playground Folder (P2P)`** — creates `.playground/shared` (including a 4 MiB test file) and writes the live pairing ticket to `.playground/ticket.txt`.
   - Run **`AltDrive: 2. Mount Playground Folder (Native FUSE)`** (or **`2b`** for zero-driver WebDAV) — mounts onto `.playground/mounted`. Edit or drop files inside `.playground/mounted` and see them sync live to `.playground/shared`.
2. **E2EE AltEngine Relay Test (against local `altengine dev`):**
   - Run **`AltDrive: Relay Test — 1. Start altengine dev Emulator (:9191)`**.
   - Run **`AltDrive: Relay Test — 2. Share Playground via altengine dev Relay`**.
   - Run **`AltDrive: Relay Test — 3. Mount Playground (Force E2EE Relay)`** — forces `--force-relay` through `ChannelStream` WebSocket relay and mounts onto `.playground/mounted-relay`.
3. **Custom Folders / Tickets:**
   - Use **`AltDrive: Share Custom Folder...`** and **`AltDrive: Mount From Pairing Ticket...`** to test any folder on your machine or across two machines.

## License

MIT — see [LICENSE](LICENSE).
