package identity

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLoadOrCreateAndTickets(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "device.key")

	id1, err := LoadOrCreate(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	id2, err := LoadOrCreate(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreate reload: %v", err)
	}
	if id1.ID != id2.ID || !id1.Public.Equal(id2.Public) {
		t.Fatalf("reloaded identity mismatch: %s vs %s", id1.ID, id2.ID)
	}

	uri, err := id1.SignTicket(PairingTicket{
		ShareID:   "shr_123",
		ShareName: "Design Assets",
		Endpoints: []string{"192.168.1.10:41234"},
		Relay: &RelayInfo{
			WSEndpoint: "wss://api.altengine.net/v1/channel/drive/streams/st_1/connect",
			StreamID:   "st_1",
			Token:      "tok.abc.def",
		},
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("SignTicket: %v", err)
	}

	parsed, pub, err := ParseAndVerifyTicket(uri)
	if err != nil {
		t.Fatalf("ParseAndVerifyTicket: %v", err)
	}
	if !pub.Equal(id1.Public) {
		t.Fatalf("public key mismatch")
	}
	if parsed.ShareID != "shr_123" || parsed.ShareName != "Design Assets" || parsed.Relay == nil {
		t.Fatalf("unexpected ticket fields: %+v", parsed)
	}

	// Tampered ticket must fail verification.
	tampered := uri[:len(uri)-2] + "AA"
	if _, _, err := ParseAndVerifyTicket(tampered); err == nil {
		t.Fatalf("expected tampered ticket to fail")
	}

	// Expired ticket must fail.
	expiredURI, err := id1.SignTicket(PairingTicket{
		ShareID:   "shr_old",
		ShareName: "Expired",
		ExpiresAt: time.Now().Add(-time.Minute).Unix(),
	})
	if err != nil {
		t.Fatalf("SignTicket expired: %v", err)
	}
	if _, _, err := ParseAndVerifyTicket(expiredURI); err == nil {
		t.Fatalf("expected expired ticket to fail")
	}
}
