// Package transport provides a unified multiplexed, end-to-end encrypted stream
// connection (`MuxConn`) over LAN/WAN QUIC P2P and AltEngine ChannelStream relays.
package transport

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/altlimit/altdrive/internal/identity"
)

// Kind identifies which transport path is currently carrying a peer session.
type Kind string

const (
	KindLANQUIC        Kind = "lan_quic"
	KindWANQUIC        Kind = "wan_quic"
	KindAltEngineRelay Kind = "altengine_relay"
)

// MuxConn is a mutually authenticated, end-to-end encrypted multiplexed stream
// connection between two AltDrive peers.
type MuxConn interface {
	OpenStream(ctx context.Context) (io.ReadWriteCloser, error)
	AcceptStream(ctx context.Context) (io.ReadWriteCloser, error)
	RemotePubKey() ed25519.PublicKey
	RemoteAddr() string
	Kind() Kind
	Close() error
}

// DialOptions controls the P2P-first connection waterfall with automatic relay fallback.
type DialOptions struct {
	LocalIdentity *identity.Identity
	HostPubKey    ed25519.PublicKey
	Endpoints     []string            // Direct UDP host:port candidates (LAN + WAN STUN)
	Relay         *identity.RelayInfo // Optional AltEngine ChannelStream relay fallback
	DirectTimeout time.Duration       // How long to attempt direct QUIC before falling back to relay
	ForceRelay    bool                // Skip direct QUIC and connect via AltEngine ChannelStream relay (for testing/firewalls)
}

// SmartDial tries direct QUIC P2P endpoints in parallel first (Happy Eyeballs)
// and falls back seamlessly to the E2EE AltEngine ChannelStream relay if UDP
// P2P fails (e.g. symmetric NAT or corporate firewall blocking UDP).
func SmartDial(ctx context.Context, opts DialOptions) (MuxConn, error) {
	if opts.LocalIdentity == nil {
		return nil, errors.New("transport: LocalIdentity is required")
	}
	directTimeout := opts.DirectTimeout
	if directTimeout <= 0 {
		if opts.Relay != nil && opts.Relay.WSEndpoint != "" {
			directTimeout = 2500 * time.Millisecond
		} else {
			directTimeout = 6000 * time.Millisecond
		}
	}

	// Step 1: Race all direct QUIC endpoints concurrently (unless ForceRelay is requested).
	if !opts.ForceRelay && len(opts.Endpoints) > 0 {
		dctx, cancel := context.WithTimeout(ctx, directTimeout)
		conn, err := dialQUICRace(dctx, opts.LocalIdentity, opts.HostPubKey, opts.Endpoints)
		cancel()
		if err == nil {
			return conn, nil
		}
		if opts.Relay == nil {
			return nil, fmt.Errorf("transport: direct P2P failed to %v (no relay configured; check host firewall/NAT or pass --relay-url/--relay-channel): %w", opts.Endpoints, err)
		}
	}

	// Step 2: Transparent fallback to E2EE AltEngine ChannelStream WebSocket relay.
	if opts.Relay != nil && opts.Relay.WSEndpoint != "" {
		return DialRelay(ctx, opts.LocalIdentity, opts.HostPubKey, *opts.Relay)
	}

	if opts.ForceRelay {
		return nil, errors.New("transport: --force-relay requested, but pairing ticket contains no AltEngine relay")
	}
	return nil, errors.New("transport: no direct endpoints or relay available")
}

func dialQUICRace(ctx context.Context, id *identity.Identity, hostPub ed25519.PublicKey, endpoints []string) (MuxConn, error) {
	type result struct {
		conn MuxConn
		err  error
	}
	raceCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ch := make(chan result, len(endpoints))
	var wg sync.WaitGroup
	for _, ep := range endpoints {
		wg.Add(1)
		go func(addr string) {
			defer wg.Done()
			c, err := DialQUIC(raceCtx, id, hostPub, addr)
			select {
			case ch <- result{conn: c, err: err}:
			case <-raceCtx.Done():
				if c != nil {
					_ = c.Close()
				}
			}
		}(ep)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	var lastErr error
	for res := range ch {
		if res.err == nil && res.conn != nil {
			cancel()
			// Drain and close any slower winning connections asynchronously.
			go func() {
				for extra := range ch {
					if extra.conn != nil {
						_ = extra.conn.Close()
					}
				}
			}()
			return res.conn, nil
		}
		lastErr = res.err
	}
	if lastErr == nil {
		lastErr = errors.New("all QUIC endpoints failed")
	}
	return nil, lastErr
}

// isPrivateEndpoint returns true if the host:port points to loopback or RFC1918/ULA LAN.
func isPrivateEndpoint(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return host == "localhost"
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}
