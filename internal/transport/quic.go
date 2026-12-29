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
	tr      *quic.Transport
	ln      *quic.Listener
	udpConn *net.UDPConn
	port    int
}

// ListenQUIC binds a UDP socket (e.g. ":0" for ephemeral) and starts a QUIC listener.
func ListenQUIC(listenAddr string, id *identity.Identity, allow identity.PeerAuthorizer) (*QUICListener, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("transport: resolve udp addr: %w", err)
	}
	udpConn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("transport: listen udp: %w", err)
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
		tr:      tr,
		ln:      ln,
		udpConn: udpConn,
		port:    actualAddr.Port,
	}, nil
}

// Addr returns the local bound UDP address.
func (l *QUICListener) Addr() net.Addr { return l.udpConn.LocalAddr() }

// Port returns the local UDP port.
func (l *QUICListener) Port() int { return l.port }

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

// LocalEndpoints returns reachable local LAN IPv4/loopback host:port candidates.
func (l *QUICListener) LocalEndpoints() []string {
	var eps []string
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
	eps = append(eps, fmt.Sprintf("127.0.0.1:%d", l.port))
	return eps
}

// DiscoverPublicEndpoint queries STUN using an ephemeral probe (or server address)
// to discover the reflexive WAN address. Best-effort; returns "" if UDP egress is blocked.
func DiscoverPublicEndpoint(ctx context.Context, stunAddr string) (string, error) {
	if stunAddr == "" {
		stunAddr = DefaultSTUNServer
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "udp4", stunAddr)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	c, err := stun.NewClient(conn)
	if err != nil {
		return "", err
	}
	defer c.Close()

	var xorAddr stun.XORMappedAddress
	var stunErr error
	msg, err := stun.Build(stun.TransactionID, stun.BindingRequest)
	if err != nil {
		return "", err
	}
	err = c.Do(msg, func(res stun.Event) {
		if res.Error != nil {
			stunErr = res.Error
			return
		}
		stunErr = xorAddr.GetFrom(res.Message)
	})
	if err != nil {
		return "", err
	}
	if stunErr != nil {
		return "", stunErr
	}
	return net.JoinHostPort(xorAddr.IP.String(), fmt.Sprintf("%d", xorAddr.Port)), nil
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
