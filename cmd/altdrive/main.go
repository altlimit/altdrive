// Command altdrive is the single-binary P2P virtual drive & folder sharing app.
//
// Desktop mode (default, no subcommand): launches the Wails v3 tray & UI.
// Server / CLI mode: `altdrive share`, `altdrive mount`, `altdrive daemon`,
// `altdrive service`, `altdrive config`, `altdrive discover`, `altdrive status`, `altdrive cloud`.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/altlimit/altdrive/internal/cloud"
	"github.com/altlimit/altdrive/internal/daemon"
	"github.com/altlimit/altdrive/internal/pairing"
	"github.com/altlimit/altdrive/internal/service"
	"github.com/altlimit/altdrive/internal/ui"
)

// version is injected at build time via -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "altdrive: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		d, err := daemon.New("")
		if err != nil {
			return err
		}
		defer d.Shutdown()
		return ui.RunDesktop(d)
	}

	switch args[0] {
	case "share":
		return runShare(args[1:])
	case "mount":
		return runMount(args[1:])
	case "daemon":
		return runDaemon(args[1:])
	case "service":
		return runService(args[1:])
	case "config":
		return runConfig(args[1:])
	case "signal":
		return runSignal(args[1:])
	case "discover":
		return runDiscover(args[1:])
	case "status":
		return runStatus(args[1:])
	case "cloud":
		return runCloud(args[1:])
	case "version", "-v", "--version":
		fmt.Printf("altdrive %s\n", version)
		return nil
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runShare(args []string) error {
	fs := flag.NewFlagSet("share", flag.ExitOnError)
	name := fs.String("name", "", "Display name for the shared folder")
	readOnly := fs.Bool("ro", false, "Share read-only")
	listen := fs.String("listen", "0.0.0.0:0", "UDP listen address (use a fixed port like 0.0.0.0:41234 with --save)")
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory (or ALTDRIVE_DATA_DIR)")
	cfgPath := fs.String("config", "", "Explicit config.json path (or ALTDRIVE_CONFIG)")
	ticketFile := fs.String("ticket-file", "", "Optional path to write the live pairing ticket URI")
	relayURL := fs.String("relay-url", "", "Override AltEngine API base URL (or ALTDRIVE_RELAY_URL)")
	relayKey := fs.String("relay-key", "", "Override AltEngine API key (or ALTDRIVE_RELAY_KEY)")
	relayChannel := fs.String("relay-channel", "", "Override AltEngine Channel instance (or ALTDRIVE_RELAY_CHANNEL)")
	signalURL := fs.String("signal-url", "", "Override AltEngine Signaling Function URL for NAT hole-punching (or ALTDRIVE_SIGNAL_URL)")
	noSignal := fs.Bool("no-signal", false, "Disable NAT hole-punching signaling (strictly LAN / direct UDP only)")
	save := fs.Bool("save", false, "Persist this share in config.json so `altdrive daemon` / boot service auto-shares it")
	noExpire := fs.Bool("no-expire", false, "Issue a non-expiring pairing ticket (recommended for auto-mount on boot)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: altdrive share [--name NAME] [--ro] [--listen 0.0.0.0:41234] [--save] [--no-expire] <folder>")
	}

	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}
	defer d.Shutdown()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := daemon.ShareOptions{
		RootDir:       fs.Arg(0),
		Name:          *name,
		ReadOnly:      *readOnly,
		ListenAddr:    *listen,
		AdvertiseLAN:  true,
		DisableSignal: *noSignal,
		NoExpire:      *noExpire || *save,
	}
	if *relayURL != "" || *relayKey != "" || *relayChannel != "" || *signalURL != "" {
		eff := d.EffectiveCloudConfig()
		if *signalURL != "" {
			eff.SignalURL = *signalURL
		}
		if *relayURL != "" {
			eff.BaseURL = *relayURL
		} else if eff.BaseURL == "" && (*relayKey != "" || *relayChannel != "") {
			eff.BaseURL = "https://api.altengine.net"
		}
		if *relayKey != "" {
			eff.APIKey = *relayKey
		} else if eff.APIKey == "" && *relayURL != "" {
			eff.APIKey = "dev"
		}
		if *relayChannel != "" {
			eff.ChannelInstance = *relayChannel
		} else if eff.ChannelInstance == "" && (*relayURL != "" || *relayKey != "") {
			eff.ChannelInstance = "drive-relay"
		}
		opts.RelayOverride = &eff
	}

	summary, err := d.ShareFolderWithOptions(ctx, opts)
	if err != nil {
		return err
	}

	if *save {
		if err := d.SaveShareConfig(daemon.SavedShare{
			ID:         summary.ID,
			Name:       summary.Name,
			RootDir:    summary.RootDir,
			ReadOnly:   summary.ReadOnly,
			ListenAddr: summary.ListenAddr,
			TicketFile: *ticketFile,
			NoExpire:   opts.NoExpire,
			AutoStart:  true,
		}); err != nil {
			return fmt.Errorf("save share config: %w", err)
		}
		fmt.Printf("Saved share to %s (will auto-start in `altdrive daemon` / boot service)\n", d.ConfigPath())
	}

	if *ticketFile != "" {
		if err := os.MkdirAll(filepath.Dir(*ticketFile), 0o755); err == nil {
			_ = os.WriteFile(*ticketFile, []byte(summary.Ticket+"\n"), 0o600)
			if !*save {
				defer os.Remove(*ticketFile)
			}
		}
	}

	fmt.Printf("Sharing %q (%s)\n", summary.Name, summary.RootDir)
	fmt.Printf("  Device ID:    %s\n", d.Status().DeviceID)
	fmt.Printf("  Listen UDP:   %s\n", summary.ListenAddr)
	fmt.Printf("  Endpoints:    %v\n", summary.Endpoints)
	fmt.Printf("  Signal Ready: %v (NAT hole-punching)\n", summary.SignalReady)
	fmt.Printf("  Relay Ready:  %v\n", summary.RelayReady)
	if *ticketFile != "" {
		fmt.Printf("  Ticket File: %s\n", *ticketFile)
	}
	fmt.Printf("\nPairing ticket (run on another machine or terminal):\n  altdrive mount %s ./mnt-%s\n\n", summary.Ticket, summary.Name)
	fmt.Println("Press Ctrl+C to stop sharing.")
	<-ctx.Done()
	fmt.Println("\nStopping share...")
	return nil
}

func runMount(args []string) error {
	fs := flag.NewFlagSet("mount", flag.ExitOnError)
	backend := fs.String("backend", "auto", "Mount backend: auto, fuse, webdav")
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory (or ALTDRIVE_DATA_DIR)")
	cfgPath := fs.String("config", "", "Explicit config.json path (or ALTDRIVE_CONFIG)")
	ticketFile := fs.String("ticket-file", "", "Read the pairing ticket URI from this file")
	forceRelay := fs.Bool("force-relay", false, "Force E2EE AltEngine ChannelStream relay (or ALTDRIVE_FORCE_RELAY=1)")
	save := fs.Bool("save", false, "Persist this mount in config.json so `altdrive daemon` / boot service auto-mounts it")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var ticketURI, target string
	if *ticketFile != "" {
		raw, err := os.ReadFile(*ticketFile)
		if err != nil {
			return fmt.Errorf("read ticket file %s: %w (start the Share task first!)", *ticketFile, err)
		}
		ticketURI = strings.TrimSpace(string(raw))
		if fs.NArg() >= 1 {
			target = fs.Arg(0)
		}
	} else {
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: altdrive mount [--backend auto|fuse|webdav] [--force-relay] [--save] <altdrive://pair/...> <target-folder-or-drive>")
		}
		ticketURI = fs.Arg(0)
		target = fs.Arg(1)
	}

	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}
	defer d.Shutdown()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	summary, err := d.PairAndMountWithOptions(ctx, daemon.MountOptions{
		TicketURI:  ticketURI,
		TargetDir:  target,
		Backend:    *backend,
		ForceRelay: *forceRelay,
	})
	if err != nil {
		return err
	}

	if *save {
		saved := daemon.SavedMount{
			Name:       summary.ShareName,
			Target:     target,
			Backend:    *backend,
			ForceRelay: *forceRelay || cloud.ForceRelayFromEnv(),
			AutoMount:  true,
		}
		if *ticketFile != "" {
			if abs, err := filepath.Abs(*ticketFile); err == nil {
				saved.TicketFile = abs
			} else {
				saved.TicketFile = *ticketFile
			}
		} else {
			saved.Ticket = ticketURI
		}
		if err := d.SaveMountConfig(saved); err != nil {
			return fmt.Errorf("save mount config: %w", err)
		}
		fmt.Printf("Saved mount to %s (will auto-mount in `altdrive daemon` / boot service)\n", d.ConfigPath())
	}

	fmt.Printf("Mounted %q at %s\n", summary.ShareName, summary.Target)
	fmt.Printf("  Transport: %s\n", summary.TransportKind)
	fmt.Printf("  Backend:   %s\n", summary.Backend)
	if summary.LoopbackURL != "" {
		fmt.Printf("  Loopback:  %s\n", summary.LoopbackURL)
	}
	fmt.Println("Press Ctrl+C to unmount.")
	<-ctx.Done()
	fmt.Println("\nUnmounting...")
	return nil
}

func runDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory (or ALTDRIVE_DATA_DIR)")
	cfgPath := fs.String("config", "", "Explicit config.json path (or ALTDRIVE_CONFIG)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}
	defer d.Shutdown()

	st := d.Status()
	fmt.Printf("AltDrive daemon %s starting (device=%s config=%s cloud_relay=%v shares=%d mounts=%d)\n",
		version, st.DeviceID, st.ConfigPath, st.CloudEnabled, st.SavedShares, st.SavedMounts)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return d.RunBootServices(ctx, func(format string, args ...any) {
		fmt.Printf(time.Now().Format("15:04:05")+" "+format+"\n", args...)
	})
}

func runService(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: altdrive service <install|uninstall|status> [--system] [--config FILE] [--data-dir DIR]")
	}
	action := args[0]
	fs := flag.NewFlagSet("service", flag.ExitOnError)
	systemWide := fs.Bool("system", false, "Linux: install system-wide /etc/systemd/system unit (requires sudo)")
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	cfgPath := fs.String("config", "", "Explicit config.json path")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	cfg := service.Config{
		DataDir:    *dataDir,
		ConfigPath: *cfgPath,
		SystemWide: *systemWide,
	}

	switch action {
	case "install":
		st, err := service.Install(cfg)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	case "uninstall":
		if err := service.Uninstall(cfg); err != nil {
			return err
		}
		fmt.Println("AltDrive boot service uninstalled.")
		return nil
	case "status":
		st, err := service.QueryStatus(cfg)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	default:
		return fmt.Errorf("unknown service action %q (expected install, uninstall, or status)", action)
	}
}

func runConfig(args []string) error {
	sub := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	fs := flag.NewFlagSet("config", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	cfgPath := fs.String("config", "", "Explicit config.json path")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}
	switch sub {
	case "path":
		fmt.Println(d.ConfigPath())
		return nil
	case "show":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(d.EffectiveConfig())
	default:
		return fmt.Errorf("unknown config subcommand %q (expected show or path)", sub)
	}
}

const defaultSignalManifestURL = "https://raw.githubusercontent.com/altlimit/altdrive/main/deploy/signal/altengine.json"

func runSignal(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: altdrive signal <setup <url> | deploy [--local] | show>")
	}
	sub := args[0]
	fs := flag.NewFlagSet("signal", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	cfgPath := fs.String("config", "", "Explicit config.json path")
	localDev := fs.Bool("local", false, "Deploy to local `altengine dev` emulator (:9191)")
	manifest := fs.String("manifest", "", "Path or URL to deploy/signal/altengine.json")
	skipVerify := fs.Bool("skip-verify", false, "Save signal_url without probing it first")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}

	switch sub {
	case "show":
		eff := d.EffectiveCloudConfig()
		resolved := cloud.EffectiveSignalURL(eff)
		fmt.Printf("Config file: %s\n", d.ConfigPath())
		switch {
		case cloud.IsSignalDisabled(eff.SignalURL):
			fmt.Println("Signal URL:  (disabled)")
		case eff.SignalURL != "":
			fmt.Printf("Signal URL:  %s (custom)\n", eff.SignalURL)
		case resolved != "":
			fmt.Printf("Signal URL:  %s (built-in default)\n", resolved)
		default:
			fmt.Printf("Signal URL:  using BYO AltEngine Channel %q (%s)\n", eff.ChannelInstance, eff.BaseURL)
		}
		return nil

	case "reset":
		if err := d.SetSignalURL(""); err != nil {
			return err
		}
		fmt.Printf("Reset signal_url in %s to built-in default (%s).\n", d.ConfigPath(), cloud.DefaultSignalURL)
		return nil

	case "off":
		if err := d.SetSignalURL("off"); err != nil {
			return err
		}
		fmt.Printf("Disabled NAT signaling in %s (LAN/direct mode only).\n", d.ConfigPath())
		return nil

	case "setup":
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: altdrive signal setup <https://...-fn.altengine.app/signal>")
		}
		rawURL := strings.TrimSpace(fs.Arg(0))
		if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
			return fmt.Errorf("signal URL must start with http:// or https://")
		}
		if !*skipVerify {
			hc := &http.Client{Timeout: 8 * time.Second}
			resp, err := hc.Get(rawURL)
			if err != nil {
				return fmt.Errorf("could not reach signaling endpoint %s: %w (pass --skip-verify to save anyway)", rawURL, err)
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return fmt.Errorf("signaling endpoint %s returned HTTP %d: %s", rawURL, resp.StatusCode, strings.TrimSpace(string(body)))
			}
		}
		if err := d.SetSignalURL(rawURL); err != nil {
			return err
		}
		fmt.Printf("Saved signaling URL to %s:\n  signal_url = %s\n", d.ConfigPath(), rawURL)
		fmt.Println("All future `altdrive share` and `altdrive daemon` sessions will automatically use it for NAT hole-punching.")
		return nil

	case "deploy":
		manifestTarget := *manifest
		if manifestTarget == "" {
			if _, err := os.Stat("deploy/signal/altengine.json"); err == nil {
				manifestTarget = "deploy/signal/altengine.json"
			} else {
				manifestTarget = defaultSignalManifestURL
			}
		}
		if _, err := exec.LookPath("altengine"); err != nil {
			fmt.Println("`altengine` CLI not found on PATH.")
			fmt.Printf("One-click Deploy to AltEngine in your browser:\n  https://console.altengine.net/deploy?manifest=%s\n\n", defaultSignalManifestURL)
			fmt.Println("After deploying, save your endpoint locally so AltDrive always uses it:")
			fmt.Println("  altdrive signal setup https://<your-slug>-fn.altengine.app/signal")
			return nil
		}
		var cmdArgs []string
		if *localDev {
			cmdArgs = []string{"dev", "deploy", manifestTarget}
		} else {
			cmdArgs = []string{"deploy", manifestTarget}
		}
		fmt.Printf("Running: altengine %s\n", strings.Join(cmdArgs, " "))
		cmd := exec.Command("altengine", cmdArgs...)
		outBytes, err := cmd.CombinedOutput()
		outText := string(outBytes)
		fmt.Print(outText)
		if err != nil {
			return fmt.Errorf("altengine deploy failed: %w", err)
		}
		// Extract deployed functions base URL (e.g. https://<slug>-fn.altengine.app or http://127.0.0.1:9191/fn/...)
		fnRe := regexp.MustCompile(`https?://[^\s"']+(?:-fn\.[^\s/"']+|/fn/[^\s/"']+)`)
		if m := fnRe.FindString(outText); m != "" {
			sigURL := strings.TrimRight(m, "/") + "/signal"
			if err := d.SetSignalURL(sigURL); err != nil {
				return err
			}
			fmt.Printf("\nAutomatically saved signal_url to %s:\n  %s\n", d.ConfigPath(), sigURL)
			fmt.Println("Every future `altdrive share` and `altdrive daemon` will use it automatically!")
		} else {
			fmt.Println("\nDeploy succeeded! Save your deployed `/signal` function URL once with:")
			fmt.Println("  altdrive signal setup <deployed-fn-url>/signal")
		}
		return nil

	default:
		return fmt.Errorf("unknown signal subcommand %q (expected setup, deploy, or show)", sub)
	}
}

func runDiscover(args []string) error {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	timeout := fs.Duration("timeout", 3*time.Second, "Discovery window duration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fmt.Printf("Scanning LAN for AltDrive shares (%s)...\n", *timeout)
	beacons, err := pairing.Discover(context.Background(), *timeout)
	if err != nil {
		return err
	}
	if len(beacons) == 0 {
		fmt.Println("No LAN shares discovered.")
		return nil
	}
	for _, b := range beacons {
		mode := "rw"
		if b.ReadOnly {
			mode = "ro"
		}
		fmt.Printf("- %s (%s) from %s  endpoints=%v\n", b.ShareName, mode, b.DeviceID, b.Endpoints)
		if b.Ticket != "" {
			fmt.Printf("  mount: altdrive mount %s ./mnt-%s\n", b.Ticket, b.ShareName)
		}
	}
	return nil
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	cfgPath := fs.String("config", "", "Explicit config.json path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(d.Status())
}

func runCloud(args []string) error {
	fs := flag.NewFlagSet("cloud", flag.ExitOnError)
	baseURL := fs.String("url", "https://api.altengine.net", "AltEngine API base URL")
	apiKey := fs.String("api-key", "", "AltEngine org API key")
	channelInst := fs.String("channel", "", "AltEngine Channel instance name (for relay fallback)")
	blobInst := fs.String("blob", "", "AltEngine Blob instance name (for E2EE backups)")
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	cfgPath := fs.String("config", "", "Explicit config.json path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	d, err := daemon.NewWithConfig(*dataDir, *cfgPath)
	if err != nil {
		return err
	}
	if err := d.UpdateCloudConfig(cloud.Config{
		BaseURL:         *baseURL,
		APIKey:          *apiKey,
		ChannelInstance: *channelInst,
		BlobInstance:    *blobInst,
	}); err != nil {
		return err
	}
	fmt.Printf("Saved AltEngine Cloud configuration to %s.\n", d.ConfigPath())
	return nil
}

func printUsage() {
	fmt.Print(`AltDrive — Open-source P2P virtual drive & folder sharing (by AltEngine)

Usage:
  altdrive                                        Launch Wails v3 desktop UI & system tray
  altdrive share [flags] <folder>                 Share a folder (--save persists for auto-share on boot)
  altdrive mount [flags] <ticket> <target>        Mount a folder (--save persists for auto-mount on boot)
  altdrive daemon [--config FILE]                 Run background daemon (auto-shares & auto-mounts with retry)
  altdrive service <install|uninstall|status>     Install/remove OS boot service (systemd / launchd / Windows Task)
  altdrive config <show|path>                     Inspect persistent config.json and active env overrides
  altdrive signal <deploy|setup|show>             Deploy/save AltEngine signaling function for NAT hole-punching
  altdrive discover [--timeout 3s]                Scan LAN for nearby AltDrive shares
  altdrive cloud [flags]                          Save AltEngine Channels relay & Blob backup settings
  altdrive status                                 Print local Ed25519 device identity & status
  altdrive version                                Print binary version

Environment Variables (auto-relay & config):
  ALTDRIVE_SIGNAL_URL                             Deployed AltEngine Signaling Function URL (NAT hole-punching)
  ALTDRIVE_RELAY_URL / ALTENGINE_URL              AltEngine API base URL (default https://api.altengine.net)
  ALTDRIVE_RELAY_KEY / ALTENGINE_API_KEY          AltEngine org API key for automatic relay fallback
  ALTDRIVE_RELAY_CHANNEL                          AltEngine Channel instance name (enables auto-relay)
  ALTDRIVE_BLOB_INSTANCE                          AltEngine Blob instance name (E2EE backups)
  ALTDRIVE_FORCE_RELAY=1                          Always route mounts via E2EE AltEngine relay
  ALTDRIVE_CONFIG                                 Explicit path to config.json
  ALTDRIVE_DATA_DIR                               Override data/key directory
`)
}
