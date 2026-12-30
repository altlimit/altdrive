// Package daemon orchestrates AltDrive shares, paired mounts, persistent boot
// configuration (`config.json`), ALTDRIVE_* env var auto-relay, P2P QUIC
// listeners, and optional AltEngine ChannelStream relays.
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
	"strings"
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

// SavedShare defines a local folder persisted in config.json to auto-share on boot.
type SavedShare struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	RootDir    string `json:"root_dir"`
	ReadOnly   bool   `json:"read_only,omitempty"`
	ListenAddr string `json:"listen_addr,omitempty"` // Fixed port recommended for boot shares, e.g. "0.0.0.0:41234"
	TicketFile string `json:"ticket_file,omitempty"`
	NoExpire   bool   `json:"no_expire,omitempty"`
	AutoStart  bool   `json:"auto_start"`
}

// SavedMount defines a remote share persisted in config.json to auto-mount on boot.
type SavedMount struct {
	Name       string `json:"name"`
	Ticket     string `json:"ticket,omitempty"`
	TicketFile string `json:"ticket_file,omitempty"`
	Target     string `json:"target"`
	Backend    string `json:"backend,omitempty"`
	ForceRelay bool   `json:"force_relay,omitempty"`
	AutoMount  bool   `json:"auto_mount"`
}

// Config is the persistent AltDrive configuration file (`config.json`).
type Config struct {
	Cloud  cloud.Config `json:"cloud"`
	Shares []SavedShare `json:"shares,omitempty"`
	Mounts []SavedMount `json:"mounts,omitempty"`
}

// ShareSummary is a UI/CLI-friendly snapshot of a shared local folder.
type ShareSummary struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	RootDir     string   `json:"root_dir"`
	ReadOnly    bool     `json:"read_only"`
	ListenAddr  string   `json:"listen_addr"`
	Endpoints   []string `json:"endpoints"`
	Ticket      string   `json:"ticket"`
	SignalReady bool     `json:"signal_ready"`
	RelayReady  bool     `json:"relay_ready"`
	Peers       int      `json:"peers"`
	BytesSent   uint64   `json:"bytes_sent"`
	BytesRecv   uint64   `json:"bytes_recv"`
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

// DeviceStatus describes this node's identity, config path, and AltEngine cloud status.
type DeviceStatus struct {
	DeviceID     string       `json:"device_id"`
	PublicKey    string       `json:"public_key"`
	DataDir      string       `json:"data_dir"`
	ConfigPath   string       `json:"config_path"`
	CloudEnabled bool         `json:"cloud_enabled"`
	CloudConfig  cloud.Config `json:"cloud_config"`
	ShareCount   int          `json:"share_count"`
	MountCount   int          `json:"mount_count"`
	SavedShares  int          `json:"saved_shares"`
	SavedMounts  int          `json:"saved_mounts"`
}

type activeShare struct {
	id          string
	name        string
	rootDir     string
	readOnly    bool
	server      *host.Server
	listener    *transport.QUICListener
	endpoints   []string
	ticket      string
	signalReady bool
	relayReady  bool
	cancel      context.CancelFunc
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

// Daemon is the core AltDrive runtime shared by CLI, background boot service,
// and Wails v3 desktop UI.
type Daemon struct {
	dataDir    string
	configPath string
	id         *identity.Identity

	mu     sync.RWMutex
	cfg    Config
	shares map[string]*activeShare
	mounts map[string]*activeMount
}

// DefaultDataDir returns ALTDRIVE_DATA_DIR or ~/.config/altdrive.
func DefaultDataDir() string {
	if env := strings.TrimSpace(os.Getenv("ALTDRIVE_DATA_DIR")); env != "" {
		return env
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "altdrive")
}

// New initializes the AltDrive daemon using the default config path inside dataDir
// (or ALTDRIVE_CONFIG if set).
func New(dataDir string) (*Daemon, error) {
	return NewWithConfig(dataDir, strings.TrimSpace(os.Getenv("ALTDRIVE_CONFIG")))
}

// NewWithConfig initializes the AltDrive daemon with an explicit config.json path.
func NewWithConfig(dataDir, configPath string) (*Daemon, error) {
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	if configPath == "" {
		configPath = filepath.Join(dataDir, "config.json")
	}
	id, err := identity.LoadOrCreate(filepath.Join(dataDir, "device.key"))
	if err != nil {
		return nil, err
	}
	d := &Daemon{
		dataDir:    dataDir,
		configPath: configPath,
		id:         id,
		shares:     make(map[string]*activeShare),
		mounts:     make(map[string]*activeMount),
	}
	d.loadConfig()
	return d, nil
}

// ConfigPath returns the active config.json path.
func (d *Daemon) ConfigPath() string { return d.configPath }

// EffectiveCloudConfig returns saved cloud settings overlaid with ALTDRIVE_* / ALTENGINE_* env vars.
func (d *Daemon) EffectiveCloudConfig() cloud.Config {
	d.mu.RLock()
	base := d.cfg.Cloud
	d.mu.RUnlock()
	return cloud.ApplyEnv(base)
}

// EffectiveConfig returns a redacted copy of config.json (API key masked) with env overrides applied.
func (d *Daemon) EffectiveConfig() Config {
	d.mu.RLock()
	out := Config{
		Cloud:  cloud.ApplyEnv(d.cfg.Cloud),
		Shares: append([]SavedShare(nil), d.cfg.Shares...),
		Mounts: append([]SavedMount(nil), d.cfg.Mounts...),
	}
	d.mu.RUnlock()
	if out.Cloud.APIKey != "" {
		out.Cloud.APIKey = "••••••••"
	}
	return out
}

// Status returns device identity, cloud configuration, and active/saved counts.
func (d *Daemon) Status() DeviceStatus {
	effCloud := d.EffectiveCloudConfig()
	d.mu.RLock()
	defer d.mu.RUnlock()
	redacted := effCloud
	if redacted.APIKey != "" {
		redacted.APIKey = "••••••••"
	}
	return DeviceStatus{
		DeviceID:     d.id.ID,
		PublicKey:    identity.EncodePubKey(d.id.Public),
		DataDir:      d.dataDir,
		ConfigPath:   d.configPath,
		CloudEnabled: effCloud.Enabled(),
		CloudConfig:  redacted,
		ShareCount:   len(d.shares),
		MountCount:   len(d.mounts),
		SavedShares:  len(d.cfg.Shares),
		SavedMounts:  len(d.cfg.Mounts),
	}
}

// UpdateCloudConfig saves optional AltEngine Cloud / BYO-Key settings to config.json.
func (d *Daemon) UpdateCloudConfig(cfg cloud.Config) error {
	d.mu.Lock()
	if cfg.APIKey == "••••••••" {
		cfg.APIKey = d.cfg.Cloud.APIKey
	}
	d.cfg.Cloud = cfg
	d.mu.Unlock()
	return d.saveConfig()
}

// SetSignalURL saves the deployed AltEngine Signaling Function URL into config.json
// so every future share and boot daemon automatically uses it for NAT hole-punching.
func (d *Daemon) SetSignalURL(signalURL string) error {
	d.mu.Lock()
	d.cfg.Cloud.SignalURL = strings.TrimSpace(signalURL)
	d.mu.Unlock()
	return d.saveConfig()
}

// SaveShareConfig persists a share into config.json so `altdrive daemon` starts it on boot.
func (d *Daemon) SaveShareConfig(sh SavedShare) error {
	if sh.RootDir == "" {
		return errors.New("daemon: root_dir is required")
	}
	if abs, err := filepath.Abs(sh.RootDir); err == nil {
		sh.RootDir = abs
	}
	if sh.Name == "" {
		sh.Name = filepath.Base(sh.RootDir)
	}
	if sh.ID == "" {
		sh.ID = "shr_" + randomHex(8)
	}
	d.mu.Lock()
	replaced := false
	for i, existing := range d.cfg.Shares {
		if existing.ID == sh.ID || existing.RootDir == sh.RootDir {
			sh.ID = existing.ID
			d.cfg.Shares[i] = sh
			replaced = true
			break
		}
	}
	if !replaced {
		d.cfg.Shares = append(d.cfg.Shares, sh)
	}
	d.mu.Unlock()
	return d.saveConfig()
}

// SaveMountConfig persists a mount into config.json so `altdrive daemon` mounts it on boot.
func (d *Daemon) SaveMountConfig(m SavedMount) error {
	if m.Target == "" {
		return errors.New("daemon: target mount path is required")
	}
	if m.Ticket == "" && m.TicketFile == "" {
		return errors.New("daemon: ticket or ticket_file is required")
	}
	if m.Name == "" {
		if m.Ticket != "" {
			if t, _, err := identity.ParseAndVerifyTicket(m.Ticket); err == nil && t.ShareName != "" {
				m.Name = t.ShareName
			}
		}
		if m.Name == "" {
			m.Name = filepath.Base(m.Target)
		}
	}
	d.mu.Lock()
	replaced := false
	for i, existing := range d.cfg.Mounts {
		if existing.Target == m.Target {
			d.cfg.Mounts[i] = m
			replaced = true
			break
		}
	}
	if !replaced {
		d.cfg.Mounts = append(d.cfg.Mounts, m)
	}
	d.mu.Unlock()
	return d.saveConfig()
}

// ShareOptions configures ShareFolderWithOptions.
type ShareOptions struct {
	ShareID       string        // Optional stable share ID (preserved across reboots when loaded from config.json)
	RootDir       string
	Name          string
	ReadOnly      bool
	ListenAddr    string
	RelayOverride *cloud.Config // Optional per-share AltEngine relay config (overrides env + config.json)
	AdvertiseLAN  bool          // Broadcast share beacon over LAN UDP multicast
	DisableSignal bool          // Opt out of NAT hole-punching signaling (strictly LAN/direct only)
	NoExpire      bool          // Issue a persistent non-expiring ticket (for auto-mount on boot)
}

// MountOptions configures PairAndMountWithOptions.
type MountOptions struct {
	TicketURI  string
	TargetDir  string
	Backend    string
	ForceRelay bool // Bypass direct QUIC and connect via AltEngine ChannelStream relay
}

// ShareFolder starts sharing a local directory over QUIC P2P (and optionally
// mints an AltEngine ChannelStream relay if AltEngine cloud/env is configured).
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
		listenAddr = "0.0.0.0:0"
	}
	shareID := opts.ShareID
	if shareID == "" {
		shareID = "shr_" + randomHex(8)
	}
	srv, err := host.NewServer(host.ShareConfig{
		ID:       shareID,
		Name:     name,
		RootDir:  rootDir,
		ReadOnly: readOnly,
	})
	if err != nil {
		return nil, err
	}

	ln, err := transport.ListenQUIC(listenAddr, d.id, func(_ ed25519.PublicKey) bool {
		return true
	})
	if err != nil {
		_ = srv.Close()
		return nil, err
	}

	endpoints := ln.LocalEndpoints()
	if pubEp := ln.PublicEndpoint(); pubEp != "" {
		endpoints = append(endpoints, pubEp)
	}

	shareCtx, cancel := context.WithCancel(context.Background())

	// Optional AltEngine Channel signaling (NAT hole-punching) & ChannelStream relay fallback.
	var peerSignal *identity.SignalInfo
	var peerRelay *identity.RelayInfo
	signalReady := false
	relayReady := false
	ccfg := d.EffectiveCloudConfig()
	strictRelay := false
	if opts.RelayOverride != nil {
		ccfg = *opts.RelayOverride
		strictRelay = true
	}

	// 1. NAT Hole-Punching Signaling:
	//    - Disabled if --no-signal / ALTDRIVE_SIGNAL_URL=off / loopback-only bind without explicit signal URL.
	//    - Uses custom SignalURL (or default public AltDrive signaling endpoint) when set/defaulted.
	//    - Uses user's own BYO AltEngine Channel directly when API key + ChannelInstance are configured.
	loopbackOnly := strings.HasPrefix(listenAddr, "127.") || strings.HasPrefix(listenAddr, "localhost:")
	if !opts.DisableSignal && !cloud.IsSignalDisabled(ccfg.SignalURL) {
		sigURL := cloud.EffectiveSignalURL(ccfg)
		if sigURL != "" && (!loopbackOnly || ccfg.SignalURL != "") {
			sig := identity.SignalInfo{
				URL:  sigURL,
				Room: "ad_" + shareID,
			}
			peerSignal = &sig
			signalReady = true
			go ln.ServeSignaling(shareCtx, d.id, sig)
		} else if ccfg.Enabled() && ccfg.ChannelInstance != "" {
			ae := cloud.NewClient(ccfg)
			room := "sig:ad_" + shareID
			if tok, serr := ae.CreateChannelToken(ctx, room, 14400); serr == nil && tok.WSEndpoint != "" {
				sig := identity.SignalInfo{
					Room:       room,
					WSEndpoint: tok.WSEndpoint,
					Protocols:  tok.Protocols,
				}
				peerSignal = &sig
				signalReady = true
				go ln.ServeSignaling(shareCtx, d.id, sig)
			}
		}
	}

	// 2. Binary Stream Relay Fallback (when symmetric NAT or corporate firewalls block UDP completely).
	if ccfg.Enabled() && ccfg.ChannelInstance != "" {
		ae := cloud.NewClient(ccfg)
		sess, rerr := ae.CreateRelayStream(ctx, "ad-"+shareID, 14400, 16)
		if rerr != nil && strictRelay {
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
	var exp int64
	if !opts.NoExpire {
		exp = time.Now().Add(24 * time.Hour).Unix()
	}
	ticket, err := d.id.SignTicket(identity.PairingTicket{
		ShareID:   shareID,
		ShareName: name,
		Endpoints: endpoints,
		Signal:    peerSignal,
		Relay:     peerRelay,
		ReadOnly:  readOnly,
		ExpiresAt: exp,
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
		id:          shareID,
		name:        name,
		rootDir:     rootDir,
		readOnly:    readOnly,
		server:      srv,
		listener:    ln,
		endpoints:   endpoints,
		ticket:      ticket,
		signalReady: signalReady,
		relayReady:  relayReady,
		cancel:      cancel,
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
		TicketURI:  ticketURI,
		TargetDir:  targetDir,
		Backend:    backend,
		ForceRelay: cloud.ForceRelayFromEnv(),
	})
}

// PairAndMountWithOptions pairs and mounts with explicit transport/mount options.
func (d *Daemon) PairAndMountWithOptions(ctx context.Context, opts MountOptions) (*MountSummary, error) {
	ticket, hostPub, err := identity.ParseAndVerifyTicket(opts.TicketURI)
	if err != nil {
		return nil, err
	}
	forceRelay := opts.ForceRelay || cloud.ForceRelayFromEnv()
	conn, err := transport.SmartDial(ctx, transport.DialOptions{
		LocalIdentity: d.id,
		HostPubKey:    hostPub,
		Endpoints:     ticket.Endpoints,
		Signal:        ticket.Signal,
		Relay:         ticket.Relay,
		ForceRelay:    forceRelay,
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

// RunBootServices launches all auto_start shares and supervises all auto_mount
// mounts (retrying with backoff until Wi-Fi / host peers come online) until ctx
// is cancelled. This is the entrypoint for `altdrive daemon` and OS boot services.
func (d *Daemon) RunBootServices(ctx context.Context, logf func(format string, args ...any)) error {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	d.mu.RLock()
	shares := append([]SavedShare(nil), d.cfg.Shares...)
	mounts := append([]SavedMount(nil), d.cfg.Mounts...)
	d.mu.RUnlock()

	for _, sh := range shares {
		if !sh.AutoStart {
			continue
		}
		summary, err := d.ShareFolderWithOptions(ctx, ShareOptions{
			ShareID:      sh.ID,
			RootDir:      sh.RootDir,
			Name:         sh.Name,
			ReadOnly:     sh.ReadOnly,
			ListenAddr:   sh.ListenAddr,
			AdvertiseLAN: true,
			NoExpire:     sh.NoExpire,
		})
		if err != nil {
			logf("[share] failed to start %q (%s): %v", sh.Name, sh.RootDir, err)
			continue
		}
		tf := sh.TicketFile
		if tf == "" {
			tf = filepath.Join(d.dataDir, "tickets", sanitizeFileName(summary.Name)+".ticket")
		}
		if err := os.MkdirAll(filepath.Dir(tf), 0o700); err == nil {
			_ = os.WriteFile(tf, []byte(summary.Ticket+"\n"), 0o600)
		}
		logf("[share] %q (%s) listening on %s relay=%v ticket_file=%s",
			summary.Name, summary.RootDir, summary.ListenAddr, summary.RelayReady, tf)
	}

	var wg sync.WaitGroup
	for _, m := range mounts {
		if !m.AutoMount {
			continue
		}
		wg.Add(1)
		go func(sm SavedMount) {
			defer wg.Done()
			backoff := 2 * time.Second
			for ctx.Err() == nil {
				ticketURI := sm.Ticket
				if ticketURI == "" && sm.TicketFile != "" {
					if raw, err := os.ReadFile(sm.TicketFile); err == nil {
						ticketURI = strings.TrimSpace(string(raw))
					}
				}
				if ticketURI == "" {
					logf("[mount] %q waiting for ticket...", sm.Name)
				} else {
					summary, err := d.PairAndMountWithOptions(ctx, MountOptions{
						TicketURI:  ticketURI,
						TargetDir:  sm.Target,
						Backend:    sm.Backend,
						ForceRelay: sm.ForceRelay,
					})
					if err == nil {
						logf("[mount] mounted %q at %s via %s (%s)",
							summary.ShareName, summary.Target, summary.TransportKind, summary.Backend)
						return
					}
					logf("[mount] %q retry in %s: %v", sm.Name, backoff, err)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
					if backoff < 30*time.Second {
						backoff *= 2
						if backoff > 30*time.Second {
							backoff = 30 * time.Second
						}
					}
				}
			}
		}(m)
	}

	<-ctx.Done()
	wg.Wait()
	return nil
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
		ID:          s.id,
		Name:        s.name,
		RootDir:     s.rootDir,
		ReadOnly:    s.readOnly,
		ListenAddr:  s.listener.Addr().String(),
		Endpoints:   s.endpoints,
		Ticket:      s.ticket,
		SignalReady: s.signalReady,
		RelayReady:  s.relayReady,
		Peers:       peers,
		BytesSent:   sent,
		BytesRecv:   recv,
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

func (d *Daemon) loadConfig() {
	raw, err := os.ReadFile(d.configPath)
	if err != nil {
		// Fallback to legacy state.json if config.json does not exist yet.
		raw, err = os.ReadFile(filepath.Join(d.dataDir, "state.json"))
		if err != nil {
			return
		}
	}
	var cfg Config
	if json.Unmarshal(raw, &cfg) == nil {
		d.cfg = cfg
	}
}

func (d *Daemon) saveConfig() error {
	d.mu.RLock()
	cfg := d.cfg
	d.mu.RUnlock()
	if err := os.MkdirAll(filepath.Dir(d.configPath), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(d.configPath, raw, 0o600)
}

func sanitizeFileName(s string) string {
	out := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
	if out == "" {
		return "share"
	}
	return out
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
