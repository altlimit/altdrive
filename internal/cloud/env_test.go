package cloud

import "testing"

func TestApplyEnvAutoRelay(t *testing.T) {
	t.Setenv("ALTDRIVE_RELAY_KEY", "ae_env_key")
	t.Setenv("ALTDRIVE_RELAY_CHANNEL", "drive-relay")
	t.Setenv("ALTDRIVE_BLOB_INSTANCE", "drive-blobs")
	t.Setenv("ALTDRIVE_FORCE_RELAY", "true")

	cfg := ApplyEnv(Config{})
	if !cfg.Enabled() {
		t.Fatalf("expected cloud config enabled via env")
	}
	if cfg.BaseURL != "https://api.altengine.net" {
		t.Fatalf("expected default BaseURL, got %q", cfg.BaseURL)
	}
	if cfg.APIKey != "ae_env_key" || cfg.ChannelInstance != "drive-relay" || cfg.BlobInstance != "drive-blobs" {
		t.Fatalf("unexpected env config: %+v", cfg)
	}
	if !ForceRelayFromEnv() {
		t.Fatalf("expected ForceRelayFromEnv() == true")
	}

	// Explicit ALTDRIVE_RELAY_URL overrides default.
	t.Setenv("ALTDRIVE_RELAY_URL", "http://127.0.0.1:9191")
	cfg2 := ApplyEnv(Config{BaseURL: "https://old.example"})
	if cfg2.BaseURL != "http://127.0.0.1:9191" {
		t.Fatalf("expected env URL override, got %q", cfg2.BaseURL)
	}
}

func TestEffectiveSignalURLDefaultsAndOverrides(t *testing.T) {
	// Zero config uses the built-in public AltDrive signaling endpoint.
	if got := EffectiveSignalURL(Config{}); got != DefaultSignalURL {
		t.Fatalf("expected DefaultSignalURL %q, got %q", DefaultSignalURL, got)
	}
	// Explicit "off" disables signaling.
	if got := EffectiveSignalURL(Config{SignalURL: "off"}); got != "" {
		t.Fatalf("expected empty signal URL when disabled, got %q", got)
	}
	// Custom URL overrides default.
	if got := EffectiveSignalURL(Config{SignalURL: "https://custom.example/signal"}); got != "https://custom.example/signal" {
		t.Fatalf("expected custom URL, got %q", got)
	}
	// BYO AltEngine Channel + API key uses user's own channel directly unless SignalURL is also set.
	if got := EffectiveSignalURL(Config{BaseURL: "https://api.altengine.net", APIKey: "ae_1", ChannelInstance: "my-ch"}); got != "" {
		t.Fatalf("expected BYO channel to suppress default public signal URL, got %q", got)
	}
}
