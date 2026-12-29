// Package pairing provides zero-configuration LAN peer discovery so AltDrive
// instances on the same local network can find shared folders automatically.
package pairing

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"time"
)

// DiscoveryAddr is the link-local UDP multicast group for AltDrive LAN beacons.
const DiscoveryAddr = "224.0.0.251:41235"

// Beacon is a small JSON UDP announcement broadcast by a sharing peer on the LAN.
type Beacon struct {
	DeviceID  string   `json:"device_id"`
	ShareID   string   `json:"share_id"`
	ShareName string   `json:"share_name"`
	ReadOnly  bool     `json:"read_only,omitempty"`
	Endpoints []string `json:"endpoints"`
	Ticket    string   `json:"ticket,omitempty"`
	SeenAt    int64    `json:"seen_at"`
}

// Advertise periodically sends a LAN discovery beacon until ctx is cancelled.
// Best-effort: silently tolerates environments without multicast routing.
func Advertise(ctx context.Context, beacon Beacon, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	addr, err := net.ResolveUDPAddr("udp4", DiscoveryAddr)
	if err != nil {
		return
	}
	conn, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		return
	}
	defer conn.Close()

	send := func() {
		b := beacon
		b.SeenAt = time.Now().Unix()
		raw, err := json.Marshal(b)
		if err != nil {
			return
		}
		_, _ = conn.Write(raw)
	}

	send()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

// Discover listens on the LAN multicast group for `timeout` and returns unique
// shares discovered during that window.
func Discover(ctx context.Context, timeout time.Duration) ([]Beacon, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	addr, err := net.ResolveUDPAddr("udp4", DiscoveryAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenMulticastUDP("udp4", nil, addr)
	if err != nil {
		// Fallback to wildcard bind if multicast join is restricted in a sandbox.
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: addr.Port})
		if err != nil {
			return nil, err
		}
	}
	defer conn.Close()

	deadline := time.Now().Add(timeout)
	if ctxDL, ok := ctx.Deadline(); ok && ctxDL.Before(deadline) {
		deadline = ctxDL
	}
	_ = conn.SetReadDeadline(deadline)

	var mu sync.Mutex
	found := make(map[string]Beacon)
	buf := make([]byte, 8192)

	for {
		select {
		case <-ctx.Done():
			goto done
		default:
		}
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		var b Beacon
		if json.Unmarshal(buf[:n], &b) == nil && b.ShareID != "" && b.DeviceID != "" {
			b.SeenAt = time.Now().Unix()
			mu.Lock()
			found[b.DeviceID+":"+b.ShareID] = b
			mu.Unlock()
		}
	}

done:
	mu.Lock()
	defer mu.Unlock()
	out := make([]Beacon, 0, len(found))
	for _, b := range found {
		out = append(out, b)
	}
	return out, nil
}
