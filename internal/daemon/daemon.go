// Package daemon orchestrates AltDrive shares, paired mounts, local state,
// P2P QUIC listeners, and optional AltEngine ChannelStream relays. Both the
// CLI and the Wails v3 desktop UI bind directly to Daemon.
package daemon

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/altlimit/altdrive/internal/cloud"
	"github.com/altlimit/altdrive/internal/host"
	"github.com/altlimit/altdrive/internal/identity"
	"github.com/altlimit/altdrive/internal/mount"
	"github.com/altlimit/altdrive/internal/pairing"
	"github.com/altlimit/altdrive/internal/transport"
	"github.com/altlimit/altdrive/internal/vfs"
)

// ShareSummary is a UI/CLI-friendly snapshot of a shared local folder.
type ShareSummary struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	RootDir    string   `json:"root_dir"`
	ReadOnly   bool     `json:"read_only"`
	ListenAddr string   `json:"listen_addr"`
	Endpoints  []string `json:"endpoints"`
	Ticket     string   `json:"ticket"`
	RelayReady bool     `json:"relay_ready"`
	Peers      int      `json:"peers"`
	BytesSent  uint64   `json:"bytes_sent"`
	BytesRecv  uint64   `json:"bytes_recv"`
}

// MountSummary is a UI/CLI-friendly snapshot of a mounted remote folder.
type MountSummary struct {
	ID            string         `json:"id"`
	ShareID       string         `json:"share_id"`
	ShareName     string         `json:"share_name"`
	Target        string         `json:"target"`
	Backend       string         `json:"backend"`
	LoopbackURL   string         `json:"loopback_url,omitempty"`
	TransportKind transport.Kind `json:"transport_kind"`
	ReadOnly      bool           `json:"read_only"`
	Metrics       vfs.Metrics    `json:"metrics"`
}

// DeviceStatus describes this node's identity and AltEngine cloud status.
type DeviceStatus struct {
	DeviceID     string       `json:"device_id"`
	PublicKey    string       `json:"public_key"`
	DataDir      string       `json:"data_dir"`
	CloudEnabled bool         `json:"cloud_enabled"`
	CloudConfig  cloud.Config `json:"cloud_config"`
	ShareCount   int          `json:"share_count"`
	MountCount   int          `json:"mount_count"`
}

type activeShare struct {
	id         string
	name       string
	rootDir    string
	readOnly   bool
	server     *host.Server
	listener   *transport.QUICListener
	endpoints  []string
	ticket     string
	relayReady bool
	cancel     context.CancelFunc
}

type activeMount struct {
	id       string
	shareID  string
	name     string
	target   string
	readOnly bool
	client   *vfs.Client
	handle   *mount.Handle
	cancel   context.CancelFunc
}

type persistedState struct {
	Cloud cloud.Config `json:"cloud"`
}

// Daemon is the core AltDrive runtime shared by CLI and Wails v3 UI.
type Daemon struct {
	dataDir string
	id      *identity.Identity

	mu       sync.RWMutex
	cloudCfg cloud.Config
	shares   map[string]*activeShare
	mounts   map[string]*activeMount
}

// DefaultDataDir returns ~/.config/altdrive (or OS equivalent).
func DefaultDataDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "altdrive")
}

// New initializes the AltDrive daemon, loading or creating the Ed25519 device key.
func New(dataDir string) (*Daemon, error) {
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	id, err := identity.LoadOrCreate(filepath.Join(dataDir, "device.key"))
	if err != nil {
		return nil, err
	}
	d := &Daemon{
		dataDir: dataDir,
		id:      id,
		shares:  make(map[string]*activeShare),
		mounts:  make(map[string]*activeMount),
	}
	d.loadState()
	return d, nil
}

// Status returns device identity, cloud configuration, and active counts.
func (d *Daemon) Status() DeviceStatus {
	d.mu.RLock()
	defer d.mu.RUnlock()
	redacted := d.cloudCfg
	if redacted.APIKey != "" {
		redacted.APIKey = "••••••••"
	}
	return DeviceStatus{
		DeviceID:     d.id.ID,
		PublicKey:    identity.EncodePubKey(d.id.Public),
		DataDir:      d.dataDir,
		CloudEnabled: d.cloudCfg.Enabled(),
		CloudConfig:  redacted,
		ShareCount:   len(d.shares),
		MountCount:   len(d.mounts),
	}
}

// UpdateCloudConfig saves optional AltEngine Cloud / BYO-Key settings.
func (d *Daemon) UpdateCloudConfig(cfg cloud.Config) error {
	d.mu.Lock()
	// Preserve existing key if UI submits masked placeholder.
	if cfg.APIKey == "••••••••" {
		cfg.APIKey = d.cloudCfg.APIKey
	}
	d.cloudCfg = cfg
	d.mu.Unlock()
	return d.saveState()
}

// ShareOptions configures ShareFolderWithOptions.
type ShareOptions struct {
	RootDir       string
	Name          string
	ReadOnly      bool
	ListenAddr    string
	RelayOverride *cloud.Config // Optional per-share AltEngine relay config (e.g. local altengine dev)
	AdvertiseLAN  bool          // Broadcast share beacon over LAN UDP multicast
}

// MountOptions configures PairAndMountWithOptions.
type MountOptions struct {
	TicketURI  string
	TargetDir  string
	Backend    string
	ForceRelay bool // Bypass direct QUIC and connect via AltEngine ChannelStream relay
}

// ShareFolder starts sharing a local directory over QUIC P2P (and optionally
// mints an AltEngine ChannelStream relay if AltEngine cloud is configured).
func (d *Daemon) ShareFolder(ctx context.Context, rootDir, name string, readOnly bool, listenAddr string) (*ShareSummary, error) {
	return d.ShareFolderWithOptions(ctx, ShareOptions{
		RootDir:      rootDir,
		Name:         name,
		ReadOnly:     readOnly,
		ListenAddr:   listenAddr,
		AdvertiseLAN: true,
	})
}

// ShareFolderWithOptions starts sharing a local directory with explicit options.
func (d *Daemon) ShareFolderWithOptions(ctx context.Context, opts ShareOptions) (*ShareSummary, error) {
	rootDir := opts.RootDir
	name := opts.Name
	readOnly := opts.ReadOnly
	listenAddr := opts.ListenAddr
	if listenAddr == "" {
		listenAddr = ":0"
	}
	shareID := "shr_" + randomHex(8)
	srv, err := host.NewServer(host.ShareConfig{
		ID:       shareID,
		Name:     name,
		RootDir:  rootDir,
		ReadOnly: readOnly,
	})
	if err != nil {
		return nil, err
	}

	// Open-ticket pairing: any peer holding the signed ticket's share ID is verified
	// via mutual Ed25519 TLS 1.3 (peer ACL pinning can narrow this further per share).
	ln, err := transport.ListenQUIC(listenAddr, d.id, func(_ ed25519.PublicKey) bool {
		return true
	})
	if err != nil {
		_ = srv.Close()
		return nil, err
	}

	endpoints := ln.LocalEndpoints()
	// Best-effort STUN public IP discovery (fast timeout, never blocks LAN sharing).
	stunCtx, stunCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	if pubEp, err := transport.DiscoverPublicEndpoint(stunCtx, transport.DefaultSTUNServer); err == nil && pubEp != "" {
		endpoints = append(endpoints, pubEp)
	}
	stunCancel()

	shareCtx, cancel := context.WithCancel(context.Background())

	// Optional AltEngine ChannelStream fallback relay when configured.
	var peerRelay *identity.RelayInfo
	relayReady := false
	d.mu.RLock()
	ccfg := d.cloudCfg
	d.mu.RUnlock()
	if opts.RelayOverride != nil {
		ccfg = *opts.RelayOverride
	}
	if ccfg.Enabled() && ccfg.ChannelInstance != "" {
		ae := cloud.NewClient(ccfg)
		sess, rerr := ae.CreateRelayStream(ctx, "ad-"+shareID, 3600, 4)
		if rerr != nil && opts.RelayOverride != nil {
			cancel()
			_ = ln.Close()
			_ = srv.Close()
			return nil, fmt.Errorf("daemon: create AltEngine relay stream: %w", rerr)
		}
		if rerr == nil {
			pr := sess.PeerRelayInfo()
			peerRelay = &pr
			relayReady = true
			hostRelay := sess.HostRelayInfo()
			go func() {
				for shareCtx.Err() == nil {
					conn, err := transport.AcceptRelay(shareCtx, d.id, func(_ ed25519.PublicKey) bool {
						return true
					}, hostRelay)
					if err != nil {
						if shareCtx.Err() != nil {
							return
						}
						time.Sleep(time.Second)
						continue
					}
					_ = srv.ServeConn(shareCtx, conn)
				}
			}()
		}
	}

	if name == "" {
		name = filepath.Base(rootDir)
	}
	ticket, err := d.id.SignTicket(identity.PairingTicket{
		ShareID:   shareID,
		ShareName: name,
		Endpoints: endpoints,
		Relay:     peerRelay,
		ReadOnly:  readOnly,
		ExpiresAt: time.Now().Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		cancel()
		_ = ln.Close()
		_ = srv.Close()
		return nil, err
	}

	if opts.AdvertiseLAN {
		go pairing.Advertise(shareCtx, pairing.Beacon{
			DeviceID:  d.id.ID,
			ShareID:   shareID,
			ShareName: name,
			ReadOnly:  readOnly,
			Endpoints: endpoints,
			Ticket:    ticket,
		}, 2*time.Second)
	}

	go func() {
		for {
			conn, err := ln.Accept(shareCtx)
			if err != nil {
				return
			}
			go func(c transport.MuxConn) {
				_ = srv.ServeConn(shareCtx, c)
			}(conn)
		}
	}()

	as := &activeShare{
		id:         shareID,
		name:       name,
		rootDir:    rootDir,
		readOnly:   readOnly,
		server:     srv,
		listener:   ln,
		endpoints:  endpoints,
		ticket:     ticket,
		relayReady: relayReady,
		cancel:     cancel,
	}
	d.mu.Lock()
	d.shares[shareID] = as
	d.mu.Unlock()

	return shareSummaryOf(as), nil
}

// StopShare stops sharing a local folder and disconnects active peers.
func (d *Daemon) StopShare(shareID string) error {
	d.mu.Lock()
	as, ok := d.shares[shareID]
	if ok {
		delete(d.shares, shareID)
	}
	d.mu.Unlock()
	if !ok {
		return fmt.Errorf("daemon: share %s not found", shareID)
	}
	as.cancel()
	_ = as.listener.Close()
	return as.server.Close()
}

// ListShares returns all currently shared folders and live transfer metrics.
func (d *Daemon) ListShares() []ShareSummary {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]ShareSummary, 0, len(d.shares))
	for _, s := range d.shares {
		out = append(out, *shareSummaryOf(s))
	}
	return out
}

// PairAndMount verifies a signed `altdrive://pair/...` ticket, connects over
// direct QUIC P2P (or seamlessly falls back to AltEngine ChannelStream relay),
// and mounts the remote share at targetDir.
func (d *Daemon) PairAndMount(ctx context.Context, ticketURI, targetDir, backend string) (*MountSummary, error) {
	return d.PairAndMountWithOptions(ctx, MountOptions{
		TicketURI: ticketURI,
		TargetDir: targetDir,
		Backend:   backend,
	})
}

// PairAndMountWithOptions pairs and mounts with explicit transport/mount options.
func (d *Daemon) PairAndMountWithOptions(ctx context.Context, opts MountOptions) (*MountSummary, error) {
	ticket, hostPub, err := identity.ParseAndVerifyTicket(opts.TicketURI)
	if err != nil {
		return nil, err
	}
	conn, err := transport.SmartDial(ctx, transport.DialOptions{
		LocalIdentity: d.id,
		HostPubKey:    hostPub,
		Endpoints:     ticket.Endpoints,
		Relay:         ticket.Relay,
		DirectTimeout: 2500 * time.Millisecond,
		ForceRelay:    opts.ForceRelay,
	})
	if err != nil {
		return nil, err
	}

	vfsClient, err := vfs.NewClient(ctx, conn, vfs.Options{
		ShareID:       ticket.ShareID,
		CacheMaxBytes: 256 << 20, // 256 MiB in-memory LRU cache
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	mntCtx, cancel := context.WithCancel(context.Background())
	handle, err := mount.Mount(mntCtx, vfsClient, mount.Options{
		ShareName: vfsClient.ShareName(),
		Target:    opts.TargetDir,
		ReadOnly:  vfsClient.ReadOnly(),
		Backend:   opts.Backend,
	})
	if err != nil {
		cancel()
		_ = vfsClient.Close()
		return nil, err
	}

	mntID := "mnt_" + randomHex(6)
	am := &activeMount{
		id:       mntID,
		shareID:  ticket.ShareID,
		name:     vfsClient.ShareName(),
		target:   handle.Target,
		readOnly: vfsClient.ReadOnly(),
		client:   vfsClient,
		handle:   handle,
		cancel:   cancel,
	}
	d.mu.Lock()
	d.mounts[mntID] = am
	d.mu.Unlock()

	return mountSummaryOf(am), nil
}

// Unmount disconnects and unmounts a mounted remote folder.
func (d *Daemon) Unmount(mountID string) error {
	d.mu.Lock()
	am, ok := d.mounts[mountID]
	if ok {
		delete(d.mounts, mountID)
	}
	d.mu.Unlock()
	if !ok {
		return fmt.Errorf("daemon: mount %s not found", mountID)
	}
	am.cancel()
	var errs []error
	if err := am.handle.Unmount(); err != nil {
		errs = append(errs, err)
	}
	if err := am.client.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ListMounts returns all currently mounted shares and live streaming metrics.
func (d *Daemon) ListMounts() []MountSummary {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]MountSummary, 0, len(d.mounts))
	for _, m := range d.mounts {
		out = append(out, *mountSummaryOf(m))
	}
	return out
}

// Shutdown cleanly unmounts every drive and stops every share listener.
func (d *Daemon) Shutdown() {
	d.mu.Lock()
	shares := d.shares
	mounts := d.mounts
	d.shares = make(map[string]*activeShare)
	d.mounts = make(map[string]*activeMount)
	d.mu.Unlock()

	for _, m := range mounts {
		m.cancel()
		_ = m.handle.Unmount()
		_ = m.client.Close()
	}
	for _, s := range shares {
		s.cancel()
		_ = s.listener.Close()
		_ = s.server.Close()
	}
}

func shareSummaryOf(s *activeShare) *ShareSummary {
	sent, recv, peers := s.server.Stats()
	return &ShareSummary{
		ID:         s.id,
		Name:       s.name,
		RootDir:    s.rootDir,
		ReadOnly:   s.readOnly,
		ListenAddr: s.listener.Addr().String(),
		Endpoints:  s.endpoints,
		Ticket:     s.ticket,
		RelayReady: s.relayReady,
		Peers:      peers,
		BytesSent:  sent,
		BytesRecv:  recv,
	}
}

func mountSummaryOf(m *activeMount) *MountSummary {
	return &MountSummary{
		ID:            m.id,
		ShareID:       m.shareID,
		ShareName:     m.name,
		Target:        m.target,
		Backend:       m.handle.Backend,
		LoopbackURL:   m.handle.URL,
		TransportKind: m.client.TransportKind(),
		ReadOnly:      m.readOnly,
		Metrics:       m.client.Metrics(),
	}
}

func (d *Daemon) statePath() string { return filepath.Join(d.dataDir, "state.json") }

func (d *Daemon) loadState() {
	raw, err := os.ReadFile(d.statePath())
	if err != nil {
		return
	}
	var st persistedState
	if json.Unmarshal(raw, &st) == nil {
		d.cloudCfg = st.Cloud
	}
}

func (d *Daemon) saveState() error {
	d.mu.RLock()
	st := persistedState{Cloud: d.cloudCfg}
	d.mu.RUnlock()
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(d.statePath(), raw, 0o600)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
