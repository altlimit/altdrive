package cloud

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateRelayStreamAndEncryptedBlobRoundTrip(t *testing.T) {
	var storedCiphertext []byte
	plaintext := []byte("confidential quarterly report — must never reach R2 in plaintext")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/channel/drive-relay/streams":
			if r.Header.Get("Authorization") != "Bearer ae_test_key" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(StreamSession{
				StreamID:      "ad-shr_1",
				ExpiresAt:     1900000000,
				MaxPeers:      2,
				MaxFrameBytes: 524288,
				WSEndpoint:    "wss://api.altengine.net/v1/channel/drive-relay/streams/ad-shr_1/connect",
				HostToken:     "h.t.1",
				PeerToken:     "p.t.2",
				HostProtocols: []string{"altengine.v1", "altengine.token.h.t.1"},
				PeerProtocols: []string{"altengine.v1", "altengine.token.p.t.2"},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/v1/blob/drive-backups/uploads":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         "blb_123",
				"upload_url": srv.URL + "/r2/blb_123",
			})

		case r.Method == http.MethodPut && r.URL.Path == "/r2/blb_123":
			storedCiphertext, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && r.URL.Path == "/v1/blob/drive-backups/blb_123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"download_url": srv.URL + "/r2/blb_123",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/r2/blb_123":
			_, _ = w.Write(storedCiphertext)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(Config{
		BaseURL:         srv.URL,
		APIKey:          "ae_test_key",
		ChannelInstance: "drive-relay",
		BlobInstance:    "drive-backups",
	})

	ctx := context.Background()

	// 1. ChannelStream relay minting.
	sess, err := c.CreateRelayStream(ctx, "ad-shr_1", 3600, 2)
	if err != nil {
		t.Fatalf("CreateRelayStream: %v", err)
	}
	if sess.StreamID != "ad-shr_1" || !strings.HasSuffix(sess.WSEndpoint, "/streams/ad-shr_1/connect") {
		t.Fatalf("unexpected stream session: %+v", sess)
	}

	// 2. Client-side E2EE AES-256-GCM upload & download via AltEngine Blob.
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		t.Fatal(err)
	}
	ref, err := c.UploadEncryptedChunk(ctx, "chunk-001.enc", key, plaintext)
	if err != nil {
		t.Fatalf("UploadEncryptedChunk: %v", err)
	}
	if ref.BlobID != "blb_123" {
		t.Fatalf("unexpected blob id: %s", ref.BlobID)
	}
	if bytes.Contains(storedCiphertext, []byte("confidential")) {
		t.Fatalf("SECURITY FAILURE: plaintext leaked into R2 object")
	}

	got, err := c.DownloadEncryptedChunk(ctx, ref.BlobID, key)
	if err != nil {
		t.Fatalf("DownloadEncryptedChunk: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("decrypted content mismatch: got %q", string(got))
	}
}
