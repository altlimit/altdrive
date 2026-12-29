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
