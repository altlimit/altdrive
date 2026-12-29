// Command altdrive is the single-binary P2P virtual drive & folder sharing app.
//
// Desktop mode (default, no subcommand): launches the Wails v3 tray & UI.
// Server / CLI mode: `altdrive share`, `altdrive mount`, `altdrive discover`, `altdrive status`, `altdrive cloud`.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/altlimit/altdrive/internal/cloud"
	"github.com/altlimit/altdrive/internal/daemon"
	"github.com/altlimit/altdrive/internal/pairing"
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
	listen := fs.String("listen", ":0", "UDP listen address (default :0)")
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	ticketFile := fs.String("ticket-file", "", "Optional path to write the live pairing ticket URI (handy for local testing)")
	relayURL := fs.String("relay-url", "", "Override AltEngine API base URL for ChannelStream relay (e.g. http://127.0.0.1:9191)")
	relayKey := fs.String("relay-key", "", "Override AltEngine API key for relay")
	relayChannel := fs.String("relay-channel", "", "Override AltEngine Channel instance name for relay")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: altdrive share [--name NAME] [--ro] [--listen :41234] [--ticket-file FILE] <folder>")
	}

	d, err := daemon.New(*dataDir)
	if err != nil {
		return err
	}
	defer d.Shutdown()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := daemon.ShareOptions{
		RootDir:      fs.Arg(0),
		Name:         *name,
		ReadOnly:     *readOnly,
		ListenAddr:   *listen,
		AdvertiseLAN: true,
	}
	if *relayURL != "" || *relayChannel != "" {
		urlVal := *relayURL
		if urlVal == "" {
			urlVal = "http://127.0.0.1:9191"
		}
		keyVal := *relayKey
		if keyVal == "" {
			keyVal = "dev"
		}
		chVal := *relayChannel
		if chVal == "" {
			chVal = "drive-relay"
		}
		opts.RelayOverride = &cloud.Config{
			BaseURL:         urlVal,
			APIKey:          keyVal,
			ChannelInstance: chVal,
		}
	}

	summary, err := d.ShareFolderWithOptions(ctx, opts)
	if err != nil {
		return err
	}

	if *ticketFile != "" {
		if err := os.MkdirAll(filepath.Dir(*ticketFile), 0o755); err == nil {
			_ = os.WriteFile(*ticketFile, []byte(summary.Ticket+"\n"), 0o600)
			defer os.Remove(*ticketFile)
		}
	}

	fmt.Printf("Sharing %q (%s)\n", summary.Name, summary.RootDir)
	fmt.Printf("  Device ID:   %s\n", d.Status().DeviceID)
	fmt.Printf("  Listen UDP:  %s\n", summary.ListenAddr)
	fmt.Printf("  Endpoints:   %v\n", summary.Endpoints)
	fmt.Printf("  Relay Ready: %v\n", summary.RelayReady)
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
	dataDir := fs.String("data-dir", "", "AltDrive config/key directory")
	ticketFile := fs.String("ticket-file", "", "Read the pairing ticket URI from this file instead of passing it as an arg")
	forceRelay := fs.Bool("force-relay", false, "Bypass direct QUIC P2P and force E2EE AltEngine ChannelStream relay")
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
			return fmt.Errorf("usage: altdrive mount [--backend auto|fuse|webdav] [--force-relay] <altdrive://pair/...> <target-folder-or-drive>")
		}
		ticketURI = fs.Arg(0)
		target = fs.Arg(1)
	}

	d, err := daemon.New(*dataDir)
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	d, err := daemon.New(*dataDir)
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	d, err := daemon.New(*dataDir)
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
	fmt.Println("Saved AltEngine Cloud configuration.")
	return nil
}

func printUsage() {
	fmt.Print(`AltDrive — Open-source P2P virtual drive & folder sharing (by AltEngine)

Usage:
  altdrive                                   Launch Wails v3 desktop UI & system tray
  altdrive share [flags] <folder>            Share a local folder over P2P QUIC (+ optional relay)
  altdrive mount [flags] <ticket> <target>   Pair and mount a shared folder locally
  altdrive discover [--timeout 3s]           Scan LAN for nearby AltDrive shares
  altdrive cloud [flags]                     Configure optional AltEngine Channels relay & Blob backup
  altdrive status                            Print local Ed25519 device identity & config
`)
}
