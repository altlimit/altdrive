package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/quic-go/quic-go"

	"github.com/altlimit/altdrive/internal/identity"
)

// punchSignal is the tiny JSON message exchanged over an AltEngine Channel room
// to coordinate simultaneous QUIC UDP hole-punching across two NAT routers.
type punchSignal struct {
	Type      string   `json:"type"` // "punch_req" | "punch_ack"
	SenderID  string   `json:"sender_id"`
	Endpoints []string `json:"endpoints"`
}

// signalTokenResponse matches both AltEngine's POST /v1/channel/:inst/tokens
// and AltDrive's deployed Signaling Function (`deploy/signal/app/fns/signal.mjs`).
type signalTokenResponse struct {
	WSEndpoint string   `json:"ws_endpoint"`
	Protocols  []string `json:"protocols"`
	WSURL      string   `json:"ws_url"`
	Channel    string   `json:"channel"`
}

func resolveSignalSocket(ctx context.Context, info identity.SignalInfo) (wsURL string, protocols []string, room string, err error) {
	room = info.Room
	if room == "" {
		return "", nil, "", errors.New("transport: signal room is empty")
	}
	if info.URL != "" {
		body, _ := json.Marshal(map[string]string{"room": room})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, info.URL, bytes.NewReader(body))
		if err != nil {
			return "", nil, "", err
		}
		req.Header.Set("Content-Type", "application/json")
		hc := &http.Client{Timeout: 8 * time.Second}
		resp, err := hc.Do(req)
		if err != nil {
			return "", nil, "", fmt.Errorf("transport: signal function %s: %w", info.URL, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", nil, "", fmt.Errorf("transport: signal function HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var tok signalTokenResponse
		if err := json.Unmarshal(raw, &tok); err != nil {
			return "", nil, "", fmt.Errorf("transport: decode signal response: %w", err)
		}
		if tok.Channel != "" {
			room = tok.Channel
		}
		wsURL = tok.WSEndpoint
		protocols = tok.Protocols
		if wsURL == "" {
			wsURL = tok.WSURL
		}
		if wsURL == "" {
			return "", nil, "", errors.New("transport: signal function returned no ws_endpoint")
		}
		return wsURL, protocols, room, nil
	}
	if info.WSEndpoint != "" {
		return info.WSEndpoint, info.Protocols, room, nil
	}
	return "", nil, "", errors.New("transport: signal info has neither url nor ws_endpoint")
}

func dialSignalChannel(ctx context.Context, info identity.SignalInfo) (*websocket.Conn, string, error) {
	wsURL, protocols, room, err := resolveSignalSocket(ctx, info)
	if err != nil {
		return nil, "", err
	}
	opts := &websocket.DialOptions{}
	if len(protocols) > 0 {
		opts.Subprotocols = protocols
	}
	ws, _, err := websocket.Dial(ctx, wsURL, opts)
	if err != nil {
		return nil, "", fmt.Errorf("transport: dial signal ws %s: %w", wsURL, err)
	}
	ws.SetReadLimit(64 * 1024)
	return ws, room, nil
}

func publishSignal(ctx context.Context, ws *websocket.Conn, room string, msg punchSignal) error {
	frame, err := json.Marshal(map[string]any{
		"type":    "publish",
		"channel": room,
		"data":    msg,
	})
	if err != nil {
		return err
	}
	return ws.Write(ctx, websocket.MessageText, frame)
}

func readPunchSignal(ctx context.Context, ws *websocket.Conn, myID string) (*punchSignal, error) {
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			return nil, err
		}
		if typ != websocket.MessageText {
			continue
		}
		if string(data) == "pong" || string(data) == "ping" {
			continue
		}
		var env struct {
			Type    string          `json:"type"`
			Channel string          `json:"channel"`
			Data    json.RawMessage `json:"data"`
		}
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		// Skip control acks like {"type":"subscribed"} or {"type":"published"}.
		if env.Type != "" || len(env.Data) == 0 {
			continue
		}
		var msg punchSignal
		if json.Unmarshal(env.Data, &msg) != nil || msg.Type == "" {
			continue
		}
		if msg.SenderID == myID {
			continue
		}
		return &msg, nil
	}
}

// ServeSignaling keeps a lightweight AltEngine Channel WebSocket open for this
// QUIC listener, replying to client punch_req messages and firing simultaneous
// UDP hole-punch packets directly from l.udpConn toward each connecting client.
func (l *QUICListener) ServeSignaling(ctx context.Context, id *identity.Identity, info identity.SignalInfo) {
	backoff := time.Second
	for ctx.Err() == nil {
		ws, room, err := dialSignalChannel(ctx, info)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 15*time.Second {
					backoff *= 2
				}
				continue
			}
		}
		backoff = time.Second

		// Keepalive ping loop so idle signaling sockets stay healthy across NATs.
		pingDone := make(chan struct{})
		go func(c *websocket.Conn) {
			t := time.NewTicker(25 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-pingDone:
					return
				case <-t.C:
					pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
					_ = c.Write(pctx, websocket.MessageText, []byte("ping"))
					cancel()
				}
			}
		}(ws)

		for ctx.Err() == nil {
			msg, err := readPunchSignal(ctx, ws, id.ID)
			if err != nil {
				break
			}
			if msg.Type != "punch_req" {
				continue
			}
			// Reply with our freshest endpoints AND punch back from l.udpConn immediately.
			eps := l.LocalEndpoints()
			if pub := l.PublicEndpoint(); pub != "" {
				eps = append(eps, pub)
			}
			pubCtx, pubCancel := context.WithTimeout(ctx, 3*time.Second)
			_ = publishSignal(pubCtx, ws, room, punchSignal{
				Type:      "punch_ack",
				SenderID:  id.ID,
				Endpoints: eps,
			})
			pubCancel()

			go func(targets []string) {
				pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				l.PunchUDP(pctx, targets)
			}(msg.Endpoints)
		}
		close(pingDone)
		_ = ws.Close(websocket.StatusNormalClosure, "reconnect")
	}
}

// dialQUICWithPunch binds a single client UDP4 socket, discovers its STUN
// reflexive public IP:port, exchanges endpoints with the host over the AltEngine
// Channel signaling room, fires simultaneous UDP punch packets from BOTH sides,
// and dials QUIC directly on that exact punched UDP socket.
func dialQUICWithPunch(ctx context.Context, id *identity.Identity, hostPub ed25519.PublicKey, initialEndpoints []string, sig identity.SignalInfo) (MuxConn, error) {
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, fmt.Errorf("transport: punch listen udp4: %w", err)
	}
	port := udpConn.LocalAddr().(*net.UDPAddr).Port

	// 1. Discover our own STUN reflexive public IP:port on this exact UDP socket.
	var myEndpoints []string
	stunCtx, stunCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	if pubEp, err := discoverSTUNOnConn(stunCtx, udpConn, DefaultSTUNServer); err == nil && pubEp != "" {
		myEndpoints = append(myEndpoints, pubEp)
	}
	stunCancel()
	myEndpoints = append(myEndpoints, localIPv4Endpoints(port)...)

	// 2. Connect to signaling channel & send punch_req with our STUN + LAN endpoints.
	ws, room, err := dialSignalChannel(ctx, sig)
	if err != nil {
		_ = udpConn.Close()
		return nil, err
	}
	defer ws.Close(websocket.StatusNormalClosure, "done")

	if err := publishSignal(ctx, ws, room, punchSignal{
		Type:      "punch_req",
		SenderID:  id.ID,
		Endpoints: myEndpoints,
	}); err != nil {
		_ = udpConn.Close()
		return nil, fmt.Errorf("transport: publish punch_req: %w", err)
	}

	// Wait briefly for host's punch_ack (which also triggers host's simultaneous UDP punch).
	targetSet := make(map[string]struct{})
	for _, ep := range initialEndpoints {
		if ep != "" {
			targetSet[ep] = struct{}{}
		}
	}
	ackCtx, ackCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	if ack, err := readPunchSignal(ackCtx, ws, id.ID); err == nil && ack.Type == "punch_ack" {
		for _, ep := range ack.Endpoints {
			if ep != "" {
				targetSet[ep] = struct{}{}
			}
		}
	}
	ackCancel()

	targets := make([]string, 0, len(targetSet))
	for ep := range targetSet {
		targets = append(targets, ep)
	}

	// 3. Fire outbound UDP punch packets from our client socket so our own NAT router opens.
	punchCtx, punchCancel := context.WithTimeout(ctx, 350*time.Millisecond)
	punchUDPOnConn(punchCtx, udpConn, targets)
	punchCancel()

	// 4. Hand the exact punched UDP socket to quic.Transport and race all host targets.
	tlsCfg, err := id.ClientTLSConfig(hostPub)
	if err != nil {
		_ = udpConn.Close()
		return nil, err
	}
	tr := &quic.Transport{Conn: udpConn}
	conn, dialErr := dialOnTransportRace(ctx, tr, tlsCfg, targets)
	if dialErr != nil {
		_ = tr.Close()
		_ = udpConn.Close()
		return nil, dialErr
	}
	return conn, nil
}

type ownedQuicMuxConn struct {
	*quicMuxConn
	tr      *quic.Transport
	udpConn *net.UDPConn
}

func (o *ownedQuicMuxConn) Close() error {
	err := o.quicMuxConn.Close()
	_ = o.tr.Close()
	_ = o.udpConn.Close()
	return err
}

func dialOnTransportRace(ctx context.Context, tr *quic.Transport, tlsCfg *tlsConfigAlias, targets []string) (MuxConn, error) {
	type res struct {
		conn *quic.Conn
		addr string
		err  error
	}
	raceCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ch := make(chan res, len(targets))
	var wg sync.WaitGroup
	for _, ep := range targets {
		wg.Add(1)
		go func(addr string) {
			defer wg.Done()
			raddr, err := net.ResolveUDPAddr("udp4", addr)
			if err != nil {
				ch <- res{err: err}
				return
			}
			c, err := tr.Dial(raceCtx, raddr, tlsCfg.Clone(), defaultQUICConfig())
			select {
			case ch <- res{conn: c, addr: addr, err: err}:
			case <-raceCtx.Done():
				if c != nil {
					_ = c.CloseWithError(0, "lost race")
				}
			}
		}(ep)
	}
	go func() {
		wg.Wait()
		close(ch)
	}()

	var lastErr error
	for r := range ch {
		if r.err == nil && r.conn != nil {
			cancel()
			go func() {
				for extra := range ch {
					if extra.conn != nil {
						_ = extra.conn.CloseWithError(0, "lost race")
					}
				}
			}()
			pub, err := peerKeyFromTLS(r.conn.ConnectionState().TLS.PeerCertificates)
			if err != nil {
				_ = r.conn.CloseWithError(1, "invalid peer cert")
				return nil, err
			}
			kind := KindWANQUIC
			if isPrivateEndpoint(r.addr) {
				kind = KindLANQUIC
			}
			udpConn, _ := tr.Conn.(*net.UDPConn)
			return &ownedQuicMuxConn{
				quicMuxConn: &quicMuxConn{conn: r.conn, remote: pub, kind: kind},
				tr:          tr,
				udpConn:     udpConn,
			}, nil
		}
		lastErr = r.err
	}
	if lastErr == nil {
		lastErr = errors.New("all punched QUIC endpoints failed")
	}
	return nil, lastErr
}

func localIPv4Endpoints(port int) []string {
	var eps []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return eps
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				eps = append(eps, net.JoinHostPort(v4.String(), fmt.Sprintf("%d", port)))
			}
		}
	}
	return eps
}
