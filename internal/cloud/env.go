package cloud

import (
	"os"
	"strings"
)

// ApplyEnv overlays standard ALTDRIVE_* (and ALTENGINE_*) environment variables
// onto base whenever the corresponding env var is non-empty.
//
// Supported environment variables:
//   - ALTDRIVE_SIGNAL_URL                       (deployed AltEngine Signaling Function URL)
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
