package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/altlimit/altdrive/internal/identity"
)

func TestQUICDirectMutualAuth(t *testing.T) {
	hostID, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	strangerID, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}

	ln, err := ListenQUIC("127.0.0.1:0", hostID, func(pub ed25519.PublicKey) bool {
		return pub.Equal(peerID.Public)
	})
	if err != nil {
		t.Fatalf("ListenQUIC: %v", err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Unauthorized stranger must be rejected by mutual TLS. In TLS 1.3/QUIC,
	// the client may return from Dial before the server's bad_certificate alert
	// arrives, so attempting to use a stream must fail and the server must never accept it.
	if sc, err := DialQUIC(ctx, strangerID, hostID.Public, ln.Addr().String()); err == nil {
		st, serr := sc.OpenStream(ctx)
		if serr == nil {
			_, _ = st.Write([]byte("hi"))
			var one [1]byte
			_, serr = st.Read(one[:])
		}
		_ = sc.Close()
		if serr == nil {
			t.Fatalf("expected unauthorized stranger stream to be rejected by server mutual TLS")
		}
	}

	accepted := make(chan MuxConn, 1)
	go func() {
		c, err := ln.Accept(ctx)
		if err == nil {
			accepted <- c
		}
	}()

	clientConn, err := DialQUIC(ctx, peerID, hostID.Public, ln.Addr().String())
	if err != nil {
		t.Fatalf("DialQUIC: %v", err)
	}
	defer clientConn.Close()

	if clientConn.Kind() != KindLANQUIC {
		t.Fatalf("expected KindLANQUIC, got %s", clientConn.Kind())
	}

	serverConn := <-accepted
	defer serverConn.Close()

	go func() {
		st, err := serverConn.AcceptStream(ctx)
		if err != nil {
			return
		}
		defer st.Close()
		_, _ = io.Copy(st, st)
	}()

	st, err := clientConn.OpenStream(ctx)
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	msg := bytes.Repeat([]byte("altdrive-quic-payload-"), 1024)
	if _, err := st.Write(msg); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(st, buf); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	if !bytes.Equal(buf, msg) {
		t.Fatalf("echo mismatch")
	}
	_ = st.Close()
}

// TestSmartDialFallsBackToAltEngineChannelStreamRelay simulates an AltEngine
// ChannelStream binary WebSocket DO and verifies that when direct QUIC fails,
// SmartDial transparently establishes an E2EE TLS 1.3 + yamux tunnel over WSS.
func TestSmartDialFallsBackToAltEngineChannelStreamRelay(t *testing.T) {
	hostID, _ := identity.Generate()
	peerID, _ := identity.Generate()

	// Mock AltEngine ChannelStream DO forwarding binary WebSocket frames 1:1
	// and sending JSON control messages (identical to ChannelStream.ts).
	var mu sync.Mutex
	var conns []*websocket.Conn
	var sawPlaintext bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			Subprotocols: []string{"altengine.v1"},
		})
		if err != nil {
			return
		}
		mu.Lock()
		conns = append(conns, ws)
		count := len(conns)
		mu.Unlock()

		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"ready","peers":`+string(rune('0'+count))+`}`))

		for {
			typ, data, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			// Verify the relay NEVER sees plaintext!
			if bytes.Contains(data, []byte("SECRET_FILE_CONTENT_42")) {
				mu.Lock()
				sawPlaintext = true
				mu.Unlock()
			}
			mu.Lock()
			for _, other := range conns {
				if other != ws {
					_ = other.Write(r.Context(), websocket.MessageBinary, data)
				}
			}
			mu.Unlock()
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	relayInfo := identity.RelayInfo{
		WSEndpoint: wsURL,
		StreamID:   "st_test_1",
		Token:      "a.b.c",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostReady := make(chan MuxConn, 1)
	go func() {
		c, err := AcceptRelay(ctx, hostID, func(pub ed25519.PublicKey) bool {
			return pub.Equal(peerID.Public)
		}, relayInfo)
		if err != nil {
			t.Errorf("AcceptRelay: %v", err)
			return
		}
		hostReady <- c
	}()

	// Point Endpoints at an unreachable UDP port so SmartDial fails QUIC quickly
	// and falls back to the AltEngine ChannelStream relay.
	clientConn, err := SmartDial(ctx, DialOptions{
		LocalIdentity: peerID,
		HostPubKey:    hostID.Public,
		Endpoints:     []string{"127.0.0.1:1"},
		Relay:         &relayInfo,
		DirectTimeout: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("SmartDial relay fallback: %v", err)
	}
	defer clientConn.Close()

	if clientConn.Kind() != KindAltEngineRelay {
		t.Fatalf("expected KindAltEngineRelay, got %s", clientConn.Kind())
	}

	hostConn := <-hostReady
	defer hostConn.Close()

	go func() {
		st, err := hostConn.AcceptStream(ctx)
		if err != nil {
			return
		}
		defer st.Close()
		_, _ = io.Copy(st, st)
	}()

	st, err := clientConn.OpenStream(ctx)
	if err != nil {
		t.Fatalf("OpenStream over relay: %v", err)
	}
	secret := []byte("SECRET_FILE_CONTENT_42")
	if _, err := st.Write(secret); err != nil {
		t.Fatalf("Write over relay: %v", err)
	}
	got := make([]byte, len(secret))
	if _, err := io.ReadFull(st, got); err != nil {
		t.Fatalf("ReadFull over relay: %v", err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatalf("relay echo mismatch: got %q", got)
	}
	_ = st.Close()

	mu.Lock()
	leaked := sawPlaintext
	mu.Unlock()
	if leaked {
		t.Fatalf("SECURITY FAILURE: relay saw plaintext bytes instead of E2EE ciphertext!")
	}
}
