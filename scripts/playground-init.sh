#!/usr/bin/env bash
set -euo pipefail

ROOT="${1:-.playground}"
SHARED="$ROOT/shared"
MOUNTED="$ROOT/mounted"
MOUNTED_RELAY="$ROOT/mounted-relay"

mkdir -p "$SHARED/notes" "$MOUNTED" "$MOUNTED_RELAY"

if [ ! -f "$SHARED/welcome.txt" ]; then
  cat > "$SHARED/welcome.txt" <<'EOF'
Welcome to the AltDrive local playground!

Try editing this file from `.playground/mounted/welcome.txt` and watch it update
live in `.playground/shared/welcome.txt` over P2P QUIC (or AltEngine ChannelStream relay).
EOF
fi

if [ ! -f "$SHARED/notes/roadmap.md" ]; then
  cat > "$SHARED/notes/roadmap.md" <<'EOF'
# AltDrive Playground Notes

- Direct P2P QUIC streaming with 256 KiB LRU block cache
- Live fsnotify change invalidation
- Automatic E2EE fallback over AltEngine ChannelStream
EOF
fi

if [ ! -f "$SHARED/sample-4mb.bin" ]; then
  dd if=/dev/urandom of="$SHARED/sample-4mb.bin" bs=1M count=4 status=none
fi

echo "Playground ready at $ROOT (shared: $SHARED, mount points: $MOUNTED, $MOUNTED_RELAY)"
