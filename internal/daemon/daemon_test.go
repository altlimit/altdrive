package daemon

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDaemonShareAndPairMountEndToEnd(t *testing.T) {
	hostData := t.TempDir()
	peerData := t.TempDir()
	sharedDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(sharedDir, "hello.txt"), []byte("altdrive end-to-end works!"), 0o644); err != nil {
		t.Fatal(err)
	}

	hostDaemon, err := New(hostData)
	if err != nil {
		t.Fatal(err)
	}
	defer hostDaemon.Shutdown()

	peerDaemon, err := New(peerData)
	if err != nil {
		t.Fatal(err)
	}
	defer peerDaemon.Shutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	share, err := hostDaemon.ShareFolder(ctx, sharedDir, "MyFolder", false, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ShareFolder: %v", err)
	}
	if share.Ticket == "" {
		t.Fatalf("expected non-empty pairing ticket")
	}

	mnt, err := peerDaemon.PairAndMount(ctx, share.Ticket, "", "webdav")
	if err != nil {
		t.Fatalf("PairAndMount: %v", err)
	}
	if mnt.ShareName != "MyFolder" || mnt.LoopbackURL == "" {
		t.Fatalf("unexpected mount summary: %+v", mnt)
	}

	resp, err := http.Get(mnt.LoopbackURL + "hello.txt")
	if err != nil {
		t.Fatalf("GET mounted file: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "altdrive end-to-end works!" {
		t.Fatalf("unexpected file body: %q", string(body))
	}

	if err := peerDaemon.Unmount(mnt.ID); err != nil {
		t.Fatalf("Unmount: %v", err)
	}
	if err := hostDaemon.StopShare(share.ID); err != nil {
		t.Fatalf("StopShare: %v", err)
	}
}

func TestDaemonBootConfigAutoShareAndAutoMount(t *testing.T) {
	hostData := t.TempDir()
	peerData := t.TempDir()
	sharedDir := t.TempDir()
	ticketFile := filepath.Join(hostData, "boot.ticket")

	if err := os.WriteFile(filepath.Join(sharedDir, "boot.txt"), []byte("mounted on boot!"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Persist host share into config.json, then create a fresh Daemon to simulate reboot.
	h1, err := New(hostData)
	if err != nil {
		t.Fatal(err)
	}
	if err := h1.SaveShareConfig(SavedShare{
		Name:       "BootShare",
		RootDir:    sharedDir,
		ListenAddr: "127.0.0.1:0",
		TicketFile: ticketFile,
		NoExpire:   true,
		AutoStart:  true,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Persist client mount pointing at the ticket file (simulating auto-mount on boot).
	p1, err := New(peerData)
	if err != nil {
		t.Fatal(err)
	}
	if err := p1.SaveMountConfig(SavedMount{
		Name:       "BootShare",
		TicketFile: ticketFile,
		Target:     "boot-mnt",
		Backend:    "webdav",
		AutoMount:  true,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Reload both daemons fresh from disk and launch RunBootServices.
	hostBoot, err := New(hostData)
	if err != nil {
		t.Fatal(err)
	}
	defer hostBoot.Shutdown()

	peerBoot, err := New(peerData)
	if err != nil {
		t.Fatal(err)
	}
	defer peerBoot.Shutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	go func() { _ = hostBoot.RunBootServices(ctx, nil) }()
	go func() { _ = peerBoot.RunBootServices(ctx, nil) }()

	deadline := time.Now().Add(8 * time.Second)
	var loopback string
	for time.Now().Before(deadline) {
		mounts := peerBoot.ListMounts()
		if len(mounts) == 1 && mounts[0].LoopbackURL != "" {
			loopback = mounts[0].LoopbackURL
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if loopback == "" {
		t.Fatalf("client boot daemon did not auto-mount within timeout")
	}

	resp, err := http.Get(loopback + "boot.txt")
	if err != nil {
		t.Fatalf("GET auto-mounted file: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "mounted on boot!" {
		t.Fatalf("unexpected auto-mounted file content: %q", string(body))
	}
}
