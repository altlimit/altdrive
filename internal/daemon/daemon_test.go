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
