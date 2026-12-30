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

### True NAT Hole-Punching (Built-In Default + Optional Self-Host on AltEngine)

**Zero-config default:** Out of the box, `altdrive share` automatically uses the public AltDrive signaling endpoint (`https://altdrive-signal-fns-fn.altengine.app/signal`) to coordinate simultaneous QUIC UDP hole-punching across NAT routers—with **0 bytes of file data** passing through AltEngine. Local LAN connections still bypass signaling and connect directly in `< 10 ms`.

- Disable public signaling (LAN/direct only): pass `--no-signal`, run `altdrive signal off`, or set `ALTDRIVE_SIGNAL_URL=off`.
- **Self-host your own signaling endpoint (One-Click Deploy to AltEngine):**
  https://console.altengine.net/deploy?manifest=https://raw.githubusercontent.com/altlimit/altdrive/main/deploy/signal/altengine.json
  *(or run `altdrive signal deploy` / `altdrive signal deploy --local` with the `altengine` CLI — it automatically writes `signal_url` into `~/.config/altdrive/config.json`!)*
  Then point `altdrive` at your private endpoint once:
  ```bash
  altdrive signal setup https://<your-slug>-fn.altengine.app/signal
  ```

### Optional: Auto-Relay via Environment Variables or Saved Config

Set environment variables anywhere (shell, `.env`, systemd unit, Docker) to automatically enable E2EE AltEngine `ChannelStream` relay fallback:

```bash
export ALTDRIVE_RELAY_URL="https://api.altengine.net"   # default when key + channel are set
export ALTDRIVE_RELAY_KEY="ae_..."                      # or ALTENGINE_API_KEY
export ALTDRIVE_RELAY_CHANNEL="drive-relay"
export ALTDRIVE_BLOB_INSTANCE="drive-backups"           # optional E2EE backup store
# export ALTDRIVE_FORCE_RELAY=1                         # optional: always tunnel via E2EE relay
```

Or persist them once into `~/.config/altdrive/config.json`:

```bash
altdrive cloud \
  --url https://api.altengine.net \
  --api-key ae_... \
  --channel drive-relay \
  --blob drive-backups
```

### Auto-Share & Auto-Mount on Boot (Background Service)

Persist shares and mounts into `config.json` with `--save`, then install the native OS boot service (`systemd` on Linux, `LaunchAgent` on macOS, logon task on Windows so drive letters like `Z:` appear in File Explorer):

```bash
# On the Host (use a fixed UDP port + --save so paired client tickets survive reboots):
altdrive share --save --name Work --listen 0.0.0.0:41234 ~/Work
altdrive service install

# On any Client (save the mount + install boot service with automatic reconnect/retry):
altdrive mount --save "altdrive://pair/..." ~/Drives/Work   # or Z: on Windows
altdrive service install

# Inspect effective config or run the daemon in the foreground:
altdrive config show
altdrive service status
altdrive daemon --config /path/to/config.json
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
