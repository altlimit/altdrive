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

// DialOptions controls the P2P-first connection waterfall with coordinated UDP
// hole-punching and automatic AltEngine ChannelStream relay fallback.
type DialOptions struct {
	LocalIdentity *identity.Identity
	HostPubKey    ed25519.PublicKey
	Endpoints     []string             // Direct UDP host:port candidates (LAN + STUN)
	Signal        *identity.SignalInfo // Optional AltEngine Channel signaling for NAT hole-punching
	Relay         *identity.RelayInfo  // Optional AltEngine ChannelStream relay fallback
	DirectTimeout time.Duration        // How long to attempt direct/punched QUIC before falling back to relay
	ForceRelay    bool                 // Skip direct QUIC and connect via AltEngine ChannelStream relay (for testing/firewalls)
}

// SmartDial tries direct / NAT hole-punched QUIC P2P first and falls back
// seamlessly to the E2EE AltEngine ChannelStream relay if UDP P2P fails
// (e.g. strict symmetric NAT or corporate firewall blocking UDP).
func SmartDial(ctx context.Context, opts DialOptions) (MuxConn, error) {
	if opts.LocalIdentity == nil {
		return nil, errors.New("transport: LocalIdentity is required")
	}
	directTimeout := opts.DirectTimeout
	if directTimeout <= 0 {
		if opts.Relay != nil && opts.Relay.WSEndpoint != "" {
			directTimeout = 3500 * time.Millisecond
		} else {
			directTimeout = 7000 * time.Millisecond
		}
	}

	// Step 1: Direct / Hole-Punched QUIC P2P (unless ForceRelay is requested).
	if !opts.ForceRelay {
		// Step 1a: Fast LAN/loopback shortcut — if the peer is on the same machine
		// or LAN, connect in <10ms without touching the public signaling server.
		if lanEps := filterPrivateEndpoints(opts.Endpoints); len(lanEps) > 0 && opts.Signal != nil {
			lanTimeout := 400 * time.Millisecond
			if directTimeout < lanTimeout {
				lanTimeout = directTimeout
			}
			lctx, lcancel := context.WithTimeout(ctx, lanTimeout)
			conn, err := dialQUICRace(lctx, opts.LocalIdentity, opts.HostPubKey, lanEps)
			lcancel()
			if err == nil {
				return conn, nil
			}
		}

		// Step 1b: Coordinated QUIC UDP hole-punching over AltEngine Channel signaling.
		var p2pErr error
		if opts.Signal != nil && (opts.Signal.URL != "" || opts.Signal.WSEndpoint != "") {
			pctx, cancel := context.WithTimeout(ctx, directTimeout)
			conn, err := dialQUICWithPunch(pctx, opts.LocalIdentity, opts.HostPubKey, opts.Endpoints, *opts.Signal)
			cancel()
			if err == nil {
				return conn, nil
			}
			p2pErr = err
		}

		// Step 1c: Direct QUIC race (when no signaling was configured, or as fallback if signaling failed).
		if len(opts.Endpoints) > 0 && p2pErr == nil {
			dctx, cancel := context.WithTimeout(ctx, directTimeout)
			conn, err := dialQUICRace(dctx, opts.LocalIdentity, opts.HostPubKey, opts.Endpoints)
			cancel()
			if err == nil {
				return conn, nil
			}
			p2pErr = err
		} else if len(opts.Endpoints) > 0 && p2pErr != nil {
			dctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			conn, err := dialQUICRace(dctx, opts.LocalIdentity, opts.HostPubKey, opts.Endpoints)
			cancel()
			if err == nil {
				return conn, nil
			}
		}
		if p2pErr != nil && opts.Relay == nil {
			return nil, fmt.Errorf("transport: direct P2P failed to %v (no relay configured; configure ALTDRIVE_RELAY_KEY/ALTDRIVE_RELAY_CHANNEL for symmetric-NAT fallback): %w", opts.Endpoints, p2pErr)
		}
	}

	// Step 2: Transparent fallback to E2EE AltEngine ChannelStream WebSocket relay.
	if opts.Relay != nil && opts.Relay.WSEndpoint != "" {
		return DialRelay(ctx, opts.LocalIdentity, opts.HostPubKey, *opts.Relay)
	}

	if opts.ForceRelay {
		return nil, errors.New("transport: --force-relay requested, but pairing ticket contains no AltEngine relay")
	}
	return nil, errors.New("transport: no direct endpoints, signaling, or relay available")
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

// filterPrivateEndpoints returns only loopback/RFC1918 LAN endpoints.
func filterPrivateEndpoints(endpoints []string) []string {
	var out []string
	for _, ep := range endpoints {
		if isPrivateEndpoint(ep) {
			out = append(out, ep)
		}
	}
	return out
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
