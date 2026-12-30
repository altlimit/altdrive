package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/altlimit/altdrive/internal/identity"
)

// Type aliases keep sibling files in package transport lean.
type x509CertificateAlias = x509.Certificate
type tlsConfigAlias = tls.Config

const (
	// MaxRelayFrameBytes stays comfortably inside AltEngine ChannelStream's 512 KiB
	// binary frame cap (leaving headroom for TLS record framing).
	MaxRelayFrameBytes = 256 * 1024
)

type relayMuxConn struct {
	session *yamux.Session
	tlsConn *tls.Conn
	ws      *websocket.Conn
	remote  ed25519.PublicKey
	addr    string
}

func (r *relayMuxConn) OpenStream(_ context.Context) (io.ReadWriteCloser, error) {
	return r.session.Open()
}

func (r *relayMuxConn) AcceptStream(_ context.Context) (io.ReadWriteCloser, error) {
	return r.session.Accept()
}

func (r *relayMuxConn) RemotePubKey() ed25519.PublicKey { return r.remote }
func (r *relayMuxConn) RemoteAddr() string              { return r.addr }
func (r *relayMuxConn) Kind() Kind                      { return KindAltEngineRelay }

func (r *relayMuxConn) Close() error {
	_ = r.session.Close()
	_ = r.tlsConn.Close()
	return r.ws.Close(websocket.StatusNormalClosure, "closed")
}

// DialRelay connects as the mounting peer ("client" side of TLS + yamux) to an
// AltEngine ChannelStream binary WebSocket endpoint, performs an end-to-end
// encrypted mutual-Ed25519 TLS 1.3 handshake over the binary relay frames, and
// opens a yamux stream multiplexer on top.
func DialRelay(ctx context.Context, id *identity.Identity, expectedHost ed25519.PublicKey, relay identity.RelayInfo) (MuxConn, error) {
	ws, err := dialChannelStreamWS(ctx, relay)
	if err != nil {
		return nil, err
	}
	netConn := newWSBinaryConn(ws, relay.WSEndpoint)
	tlsCfg, err := id.ClientTLSConfig(expectedHost)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "tls config")
		return nil, err
	}
	tlsConn := tls.Client(netConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = ws.Close(websocket.StatusInternalError, "tls handshake")
		return nil, fmt.Errorf("transport: relay E2EE TLS handshake: %w", err)
	}
	pub, err := peerKeyFromTLS(tlsConn.ConnectionState().PeerCertificates)
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	ycfg.MaxStreamWindowSize = 4 << 20
	sess, err := yamux.Client(tlsConn, ycfg)
	if err != nil {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("transport: relay yamux client: %w", err)
	}
	return &relayMuxConn{
		session: sess,
		tlsConn: tlsConn,
		ws:      ws,
		remote:  pub,
		addr:    "relay:" + relay.StreamID,
	}, nil
}

// AcceptRelay connects as the host peer ("server" side of TLS + yamux) to an
// AltEngine ChannelStream binary WebSocket endpoint, waits for a remote peer to
// join, completes the mutual-Ed25519 TLS 1.3 handshake, and returns a MuxConn.
func AcceptRelay(ctx context.Context, id *identity.Identity, allow identity.PeerAuthorizer, relay identity.RelayInfo) (MuxConn, error) {
	ws, err := dialChannelStreamWS(ctx, relay)
	if err != nil {
		return nil, err
	}
	netConn := newWSBinaryConn(ws, relay.WSEndpoint)
	tlsCfg, err := id.ServerTLSConfig(allow)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "tls config")
		return nil, err
	}
	tlsConn := tls.Server(netConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = ws.Close(websocket.StatusInternalError, "tls handshake")
		return nil, fmt.Errorf("transport: relay host E2EE TLS handshake: %w", err)
	}
	pub, err := peerKeyFromTLS(tlsConn.ConnectionState().PeerCertificates)
	if err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	ycfg.MaxStreamWindowSize = 4 << 20
	sess, err := yamux.Server(tlsConn, ycfg)
	if err != nil {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("transport: relay yamux server: %w", err)
	}
	return &relayMuxConn{
		session: sess,
		tlsConn: tlsConn,
		ws:      ws,
		remote:  pub,
		addr:    "relay:" + relay.StreamID,
	}, nil
}

func dialChannelStreamWS(ctx context.Context, relay identity.RelayInfo) (*websocket.Conn, error) {
	opts := &websocket.DialOptions{}
	if len(relay.Protocols) > 0 {
		opts.Subprotocols = relay.Protocols
	} else if relay.Token != "" {
		// Preferred AltEngine auth: Authorization header for non-browser clients,
		// matching src/channel/wsauth.ts.
		opts.HTTPHeader = http.Header{
			"Authorization": []string{"Bearer " + relay.Token},
		}
	}
	ws, _, err := websocket.Dial(ctx, relay.WSEndpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("transport: dial channel stream %s: %w", relay.WSEndpoint, err)
	}
	// Match ChannelStream's 512 KiB frame limit.
	ws.SetReadLimit(512*1024 + 4096)
	return ws, nil
}

// wsBinaryConn adapts an AltEngine ChannelStream WebSocket (which carries raw
// binary frames for peer data and small JSON text frames for control events
// like {"type":"ready"} / {"type":"peer_joined"}) into a standard net.Conn.
type wsBinaryConn struct {
	ws         *websocket.Conn
	remoteAddr dummyAddr
	readMu     sync.Mutex
	readBuf    bytes.Buffer
	writeMu    sync.Mutex
	closed     bool
	cancel     context.CancelFunc
	baseCtx    context.Context
	readDL     time.Time
	writeDL    time.Time
	dlMu       sync.Mutex
}

func newWSBinaryConn(ws *websocket.Conn, endpoint string) *wsBinaryConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &wsBinaryConn{
		ws:         ws,
		remoteAddr: dummyAddr(endpoint),
		baseCtx:    ctx,
		cancel:     cancel,
	}
}

func (c *wsBinaryConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	if c.readBuf.Len() > 0 {
		return c.readBuf.Read(p)
	}

	for {
		ctx, cancel := c.ctxWithDeadline(true)
		typ, data, err := c.ws.Read(ctx)
		cancel()
		if err != nil {
			return 0, err
		}
		if typ == websocket.MessageText {
			// Skip AltEngine ChannelStream JSON control notifications (ready, peer_joined, peer_left, pong).
			var ctrl struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(data, &ctrl)
			continue
		}
		if len(data) == 0 {
			continue
		}
		n := copy(p, data)
		if n < len(data) {
			_, _ = c.readBuf.Write(data[n:])
		}
		return n, nil
	}
}

func (c *wsBinaryConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > MaxRelayFrameBytes {
			chunk = p[:MaxRelayFrameBytes]
		}
		ctx, cancel := c.ctxWithDeadline(false)
		err := c.ws.Write(ctx, websocket.MessageBinary, chunk)
		cancel()
		if err != nil {
			return total, err
		}
		total += len(chunk)
		p = p[len(chunk):]
	}
	return total, nil
}

func (c *wsBinaryConn) Close() error {
	c.cancel()
	return c.ws.Close(websocket.StatusNormalClosure, "closed")
}

func (c *wsBinaryConn) LocalAddr() net.Addr  { return dummyAddr("local") }
func (c *wsBinaryConn) RemoteAddr() net.Addr { return c.remoteAddr }

func (c *wsBinaryConn) SetDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.readDL = t
	c.writeDL = t
	c.dlMu.Unlock()
	return nil
}

func (c *wsBinaryConn) SetReadDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.readDL = t
	c.dlMu.Unlock()
	return nil
}

func (c *wsBinaryConn) SetWriteDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.writeDL = t
	c.dlMu.Unlock()
	return nil
}

func (c *wsBinaryConn) ctxWithDeadline(isRead bool) (context.Context, context.CancelFunc) {
	c.dlMu.Lock()
	dl := c.writeDL
	if isRead {
		dl = c.readDL
	}
	c.dlMu.Unlock()
	if dl.IsZero() {
		return context.WithCancel(c.baseCtx)
	}
	return context.WithDeadline(c.baseCtx, dl)
}

type dummyAddr string

func (d dummyAddr) Network() string { return "altengine-stream" }
func (d dummyAddr) String() string  { return string(d) }

var _ net.Conn = (*wsBinaryConn)(nil)
var _ = errors.New
