package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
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

// TestCoordinatedQUICUDPHolePunching exercises the full AltEngine Signaling
// Function + AltEngine Channel WS pub/sub room + simultaneous UDP punch flow
// between a host QUICListener and a mounting peer calling SmartDial.
func TestCoordinatedQUICUDPHolePunching(t *testing.T) {
	hostID, _ := identity.Generate()
	peerID, _ := identity.Generate()

	// Mock AltEngine Signaling Function (POST /signal) + Channel pub/sub WS (/ws).
	var mu sync.Mutex
	rooms := map[string][]*websocket.Conn{}
	sawPunchReq := false
	sawPunchAck := false

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/signal":
			var req struct {
				Room string `json:"room"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			ch := "sig:" + req.Room
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?channel=" + ch
			_ = json.NewEncoder(w).Encode(map[string]any{
				"channel":     ch,
				"ws_endpoint": wsURL,
				"protocols":   []string{"altengine.v1"},
			})
		case "/ws":
			ch := r.URL.Query().Get("channel")
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"altengine.v1"}})
			if err != nil {
				return
			}
			mu.Lock()
			rooms[ch] = append(rooms[ch], ws)
			mu.Unlock()
			defer func() {
				mu.Lock()
				list := rooms[ch]
				for i, c := range list {
					if c == ws {
						rooms[ch] = append(list[:i], list[i+1:]...)
						break
					}
				}
				mu.Unlock()
				_ = ws.Close(websocket.StatusNormalClosure, "")
			}()

			for {
				typ, data, err := ws.Read(r.Context())
				if err != nil {
					return
				}
				if typ != websocket.MessageText {
					continue
				}
				var frame struct {
					Type    string          `json:"type"`
					Channel string          `json:"channel"`
					Data    json.RawMessage `json:"data"`
				}
				if json.Unmarshal(data, &frame) != nil || frame.Type != "publish" {
					continue
				}
				if bytes.Contains(frame.Data, []byte(`"punch_req"`)) {
					mu.Lock()
					sawPunchReq = true
					mu.Unlock()
				}
				if bytes.Contains(frame.Data, []byte(`"punch_ack"`)) {
					mu.Lock()
					sawPunchAck = true
					mu.Unlock()
				}
				out, _ := json.Marshal(map[string]any{
					"channel": frame.Channel,
					"data":    frame.Data,
					"ts":      time.Now().UnixMilli(),
				})
				mu.Lock()
				targets := append([]*websocket.Conn(nil), rooms[ch]...)
				mu.Unlock()
				for _, peer := range targets {
					_ = peer.Write(r.Context(), websocket.MessageText, out)
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ln, err := ListenQUIC("127.0.0.1:0", hostID, func(pub ed25519.PublicKey) bool {
		return pub.Equal(peerID.Public)
	})
	if err != nil {
		t.Fatalf("ListenQUIC: %v", err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	sigInfo := identity.SignalInfo{
		URL:  srv.URL + "/signal",
		Room: "ad_test_punch_room",
	}
	go ln.ServeSignaling(ctx, hostID, sigInfo)

	// Wait briefly for host to subscribe to signaling room.
	time.Sleep(150 * time.Millisecond)

	accepted := make(chan MuxConn, 1)
	go func() {
		c, err := ln.Accept(ctx)
		if err == nil {
			accepted <- c
		}
	}()

	// Notice Endpoints is deliberately EMPTY on the client side — the client learns
	// the host's live endpoint solely via punch_ack over the signaling channel!
	clientConn, err := SmartDial(ctx, DialOptions{
		LocalIdentity: peerID,
		HostPubKey:    hostID.Public,
		Signal:        &sigInfo,
	})
	if err != nil {
		t.Fatalf("SmartDial with signaling hole-punch: %v", err)
	}
	defer clientConn.Close()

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
		t.Fatal(err)
	}
	msg := []byte("punched-through-nat!")
	if _, err := st.Write(msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(st, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("echo mismatch: got %q", got)
	}

	mu.Lock()
	okReq, okAck := sawPunchReq, sawPunchAck
	mu.Unlock()
	if !okReq || !okAck {
		t.Fatalf("expected both punch_req and punch_ack over signaling channel (req=%v ack=%v)", okReq, okAck)
	}
}
