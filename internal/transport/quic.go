package transport

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/pion/stun/v3"
	"github.com/quic-go/quic-go"

	"github.com/altlimit/altdrive/internal/identity"
)

// DefaultSTUNServer matches AltEngine's STUN server (`src/automation/livesignal.ts`).
const DefaultSTUNServer = "stun.cloudflare.com:3478"

func defaultQUICConfig() *quic.Config {
	return &quic.Config{
		MaxIdleTimeout:                 60 * time.Second,
		KeepAlivePeriod:                15 * time.Second,
		MaxIncomingStreams:             256,
		MaxIncomingUniStreams:          0,
		InitialStreamReceiveWindow:     2 << 20,  // 2 MiB per stream
		MaxStreamReceiveWindow:         16 << 20, // 16 MiB per stream
		InitialConnectionReceiveWindow: 4 << 20,
		MaxConnectionReceiveWindow:     32 << 20,
	}
}

type quicMuxConn struct {
	conn   *quic.Conn
	remote ed25519.PublicKey
	kind   Kind
}

func (q *quicMuxConn) OpenStream(ctx context.Context) (io.ReadWriteCloser, error) {
	return q.conn.OpenStreamSync(ctx)
}

func (q *quicMuxConn) AcceptStream(ctx context.Context) (io.ReadWriteCloser, error) {
	return q.conn.AcceptStream(ctx)
}

func (q *quicMuxConn) RemotePubKey() ed25519.PublicKey { return q.remote }
func (q *quicMuxConn) RemoteAddr() string              { return q.conn.RemoteAddr().String() }
func (q *quicMuxConn) Kind() Kind                      { return q.kind }
func (q *quicMuxConn) Close() error                    { return q.conn.CloseWithError(0, "closed") }

// QUICListener accepts mutually-authenticated QUIC P2P connections on a UDP socket.
type QUICListener struct {
	tr       *quic.Transport
	ln       *quic.Listener
	udpConn  *net.UDPConn
	port     int
	bindIP   net.IP
	publicEp string // Reflexive WAN IP:port discovered via STUN on this EXACT udpConn
}

// ListenQUIC binds an IPv4 UDP socket (e.g. ":0" or "0.0.0.0:41234"), performs
// best-effort STUN discovery on that exact socket so the mapped public port
// matches the QUIC listener, and starts accepting QUIC connections.
func ListenQUIC(listenAddr string, id *identity.Identity, allow identity.PeerAuthorizer) (*QUICListener, error) {
	if listenAddr == "" {
		listenAddr = "0.0.0.0:0"
	}
	udpAddr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("transport: resolve udp4 addr: %w", err)
	}
	udpConn, err := net.ListenUDP("udp4", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("transport: listen udp4: %w", err)
	}

	// Discover reflexive WAN endpoint on the SAME UDP socket before quic.Transport
	// takes ownership of reads, so the NAT mapping points to our actual QUIC port.
	var publicEp string
	if udpAddr.IP == nil || udpAddr.IP.IsUnspecified() {
		stunCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		if ep, err := discoverSTUNOnConn(stunCtx, udpConn, DefaultSTUNServer); err == nil {
			publicEp = ep
		}
		cancel()
	}

	tlsCfg, err := id.ServerTLSConfig(allow)
	if err != nil {
		_ = udpConn.Close()
		return nil, err
	}
	tr := &quic.Transport{Conn: udpConn}
	ln, err := tr.Listen(tlsCfg, defaultQUICConfig())
	if err != nil {
		_ = tr.Close()
		_ = udpConn.Close()
		return nil, fmt.Errorf("transport: quic listen: %w", err)
	}
	actualAddr := udpConn.LocalAddr().(*net.UDPAddr)
	return &QUICListener{
		tr:       tr,
		ln:       ln,
		udpConn:  udpConn,
		port:     actualAddr.Port,
		bindIP:   actualAddr.IP,
		publicEp: publicEp,
	}, nil
}

// Addr returns the local bound UDP address.
func (l *QUICListener) Addr() net.Addr { return l.udpConn.LocalAddr() }

// Port returns the local UDP port.
func (l *QUICListener) Port() int { return l.port }

// PublicEndpoint returns the STUN-discovered WAN IP:port mapped to this socket (if any).
func (l *QUICListener) PublicEndpoint() string { return l.publicEp }

// PunchUDP sends a burst of tiny UDP hole-punching packets directly from this
// listener's bound UDP socket to each remote endpoint so our NAT router creates
// an outbound pinhole allowing the remote peer's QUIC Initial packets through.
func (l *QUICListener) PunchUDP(ctx context.Context, endpoints []string) {
	punchUDPOnConn(ctx, l.udpConn, endpoints)
}

func punchUDPOnConn(ctx context.Context, conn *net.UDPConn, endpoints []string) {
	var addrs []*net.UDPAddr
	for _, ep := range endpoints {
		if ep == "" {
			continue
		}
		a, err := net.ResolveUDPAddr("udp4", ep)
		if err != nil || a.IP == nil || a.IP.IsLoopback() {
			continue
		}
		addrs = append(addrs, a)
	}
	if len(addrs) == 0 {
		return
	}
	payload := []byte("ALTDRIVE-PUNCH")
	for i := 0; i < 6; i++ {
		for _, a := range addrs {
			_, _ = conn.WriteToUDP(payload, a)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(75 * time.Millisecond):
		}
	}
}

// Accept waits for the next authenticated peer QUIC connection.
func (l *QUICListener) Accept(ctx context.Context) (MuxConn, error) {
	conn, err := l.ln.Accept(ctx)
	if err != nil {
		return nil, err
	}
	pub, err := peerKeyFromTLS(conn.ConnectionState().TLS.PeerCertificates)
	if err != nil {
		_ = conn.CloseWithError(1, "invalid peer cert")
		return nil, err
	}
	kind := KindWANQUIC
	if isPrivateEndpoint(conn.RemoteAddr().String()) {
		kind = KindLANQUIC
	}
	return &quicMuxConn{conn: conn, remote: pub, kind: kind}, nil
}

// LocalEndpoints returns reachable local IPv4/loopback host:port candidates for this listener.
func (l *QUICListener) LocalEndpoints() []string {
	// If bound to a specific non-unspecified IP (e.g. 127.0.0.1), advertise only that IP.
	if l.bindIP != nil && !l.bindIP.IsUnspecified() {
		return []string{net.JoinHostPort(l.bindIP.String(), fmt.Sprintf("%d", l.port))}
	}
	var eps []string
	eps = append(eps, fmt.Sprintf("127.0.0.1:%d", l.port))
	ifaces, err := net.Interfaces()
	if err == nil {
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
					eps = append(eps, net.JoinHostPort(v4.String(), fmt.Sprintf("%d", l.port)))
				}
			}
		}
	}
	return eps
}

// discoverSTUNOnConn performs a single RFC 5389 STUN Binding Request directly on
// an existing unconnected UDPConn so the NAT maps the exact listening port.
func discoverSTUNOnConn(ctx context.Context, conn *net.UDPConn, stunAddr string) (string, error) {
	if stunAddr == "" {
		stunAddr = DefaultSTUNServer
	}
	raddr, err := net.ResolveUDPAddr("udp4", stunAddr)
	if err != nil {
		return "", err
	}
	req, err := stun.Build(stun.TransactionID, stun.BindingRequest)
	if err != nil {
		return "", err
	}
	dl, ok := ctx.Deadline()
	if !ok {
		dl = time.Now().Add(1500 * time.Millisecond)
	}
	_ = conn.SetDeadline(dl)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	if _, err := conn.WriteToUDP(req.Raw, raddr); err != nil {
		return "", err
	}
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return "", err
		}
		var resp stun.Message
		resp.Raw = buf[:n]
		if err := resp.Decode(); err != nil {
			continue
		}
		if resp.TransactionID != req.TransactionID {
			continue
		}
		var xorAddr stun.XORMappedAddress
		if err := xorAddr.GetFrom(&resp); err != nil {
			return "", err
		}
		return net.JoinHostPort(xorAddr.IP.String(), fmt.Sprintf("%d", xorAddr.Port)), nil
	}
}

// DiscoverPublicEndpoint queries STUN using an ephemeral probe (kept for callers
// outside ListenQUIC). Prefer QUICListener.PublicEndpoint() for actual QUIC ports.
func DiscoverPublicEndpoint(ctx context.Context, stunAddr string) (string, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return discoverSTUNOnConn(ctx, conn, stunAddr)
}

// Close shuts down the QUIC listener and underlying UDP socket.
func (l *QUICListener) Close() error {
	_ = l.ln.Close()
	_ = l.tr.Close()
	return l.udpConn.Close()
}

// DialQUIC connects directly to a peer's QUIC listener and pins its Ed25519 key.
func DialQUIC(ctx context.Context, id *identity.Identity, expectedHost ed25519.PublicKey, addr string) (MuxConn, error) {
	tlsCfg, err := id.ClientTLSConfig(expectedHost)
	if err != nil {
		return nil, err
	}
	conn, err := quic.DialAddr(ctx, addr, tlsCfg, defaultQUICConfig())
	if err != nil {
		return nil, err
	}
	pub, err := peerKeyFromTLS(conn.ConnectionState().TLS.PeerCertificates)
	if err != nil {
		_ = conn.CloseWithError(1, "invalid peer cert")
		return nil, err
	}
	kind := KindWANQUIC
	if isPrivateEndpoint(addr) {
		kind = KindLANQUIC
	}
	return &quicMuxConn{conn: conn, remote: pub, kind: kind}, nil
}

func peerKeyFromTLS(certs []*x509CertificateAlias) (ed25519.PublicKey, error) {
	if len(certs) == 0 {
		return nil, fmt.Errorf("transport: no peer certificate")
	}
	pub, ok := certs[0].PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("transport: peer cert key is not Ed25519")
	}
	return pub, nil
}
