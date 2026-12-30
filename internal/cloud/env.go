package cloud

import (
	"os"
	"strings"
)

// DefaultSignalURL is the built-in public AltDrive signaling endpoint hosted on
// AltEngine Functions (`deploy/signal/`). It mints short-lived, room-scoped
// WebSocket tokens (~500 bytes of signaling JSON per connection; zero file data
// passes through it) so NAT hole-punching works out of the box with zero setup.
//
// Users can override it with `altdrive signal setup <url>` or ALTDRIVE_SIGNAL_URL,
// or disable it completely with `ALTDRIVE_SIGNAL_URL=off` / `--no-signal`.
const DefaultSignalURL = "https://altdrive-signal-fns-fn.altengine.app/signal"

// IsSignalDisabled reports whether v explicitly disables NAT signaling.
func IsSignalDisabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "none", "false", "disabled", "0":
		return true
	default:
		return false
	}
}

// EffectiveSignalURL resolves the signaling function URL to use:
//  1. Explicit `off`/`none` disables signaling completely.
//  2. Explicit custom SignalURL (CLI / env / config.json) wins.
//  3. If a BYO AltEngine API key + ChannelInstance is configured, returns "" so
//     the daemon mints signaling tokens directly on the user's own Channel instance.
//  4. Otherwise returns DefaultSignalURL for zero-config NAT hole-punching.
func EffectiveSignalURL(cfg Config) string {
	if IsSignalDisabled(cfg.SignalURL) {
		return ""
	}
	if s := strings.TrimSpace(cfg.SignalURL); s != "" {
		return s
	}
	if cfg.Enabled() && strings.TrimSpace(cfg.ChannelInstance) != "" {
		return ""
	}
	return DefaultSignalURL
}

// ApplyEnv overlays standard ALTDRIVE_* (and ALTENGINE_*) environment variables
// onto base whenever the corresponding env var is non-empty.
//
// Supported environment variables:
//   - ALTDRIVE_SIGNAL_URL                       (custom URL, or "off" to disable default)
//   - ALTDRIVE_RELAY_URL / ALTENGINE_URL        (defaults to https://api.altengine.net when key+channel set)
//   - ALTDRIVE_RELAY_KEY / ALTENGINE_API_KEY
//   - ALTDRIVE_RELAY_CHANNEL
//   - ALTDRIVE_BLOB_INSTANCE
func ApplyEnv(base Config) Config {
	out := base
	if v := firstEnv("ALTDRIVE_SIGNAL_URL"); v != "" {
		out.SignalURL = v
	}
	if v := firstEnv("ALTDRIVE_RELAY_URL", "ALTENGINE_URL"); v != "" {
		out.BaseURL = v
	}
	if v := firstEnv("ALTDRIVE_RELAY_KEY", "ALTENGINE_API_KEY"); v != "" {
		out.APIKey = v
	}
	if v := firstEnv("ALTDRIVE_RELAY_CHANNEL"); v != "" {
		out.ChannelInstance = v
	}
	if v := firstEnv("ALTDRIVE_BLOB_INSTANCE"); v != "" {
		out.BlobInstance = v
	}
	if out.APIKey != "" && (out.ChannelInstance != "" || out.BlobInstance != "") && out.BaseURL == "" {
		out.BaseURL = "https://api.altengine.net"
	}
	return out
}

// ForceRelayFromEnv returns true if ALTDRIVE_FORCE_RELAY is set to "1", "true", or "yes".
func ForceRelayFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("ALTDRIVE_FORCE_RELAY")))
	return v == "1" || v == "true" || v == "yes"
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}
