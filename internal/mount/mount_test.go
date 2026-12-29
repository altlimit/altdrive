package mount_test

import (
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/altlimit/altdrive/internal/host"
	"github.com/altlimit/altdrive/internal/identity"
	"github.com/altlimit/altdrive/internal/mount"
	"github.com/altlimit/altdrive/internal/transport"
	"github.com/altlimit/altdrive/internal/vfs"
)

func setupP2PVFS(t *testing.T) (string, *vfs.Client, func()) {
	t.Helper()
	hostDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hostDir, "readme.txt"), []byte("hello from p2p mount!"), 0o644); err != nil {
		t.Fatal(err)
	}

	hostID, _ := identity.Generate()
	peerID, _ := identity.Generate()

	srv, err := host.NewServer(host.ShareConfig{
		ID:      "shr_mnt",
		Name:    "MountTest",
		RootDir: hostDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := transport.ListenQUIC("127.0.0.1:0", hostID, func(pub ed25519.PublicKey) bool {
		return pub.Equal(peerID.Public)
	})
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		conn, err := ln.Accept(ctx)
		if err != nil {
			return
		}
		_ = srv.ServeConn(ctx, conn)
	}()

	conn, err := transport.DialQUIC(ctx, peerID, hostID.Public, ln.Addr().String())
	if err != nil {
		cancel()
		ln.Close()
		srv.Close()
		t.Fatal(err)
	}
	client, err := vfs.NewClient(ctx, conn, vfs.Options{ShareID: "shr_mnt"})
	if err != nil {
		cancel()
		conn.Close()
		ln.Close()
		srv.Close()
		t.Fatal(err)
	}
	cleanup := func() {
		cancel()
		_ = client.Close()
		_ = ln.Close()
		_ = srv.Close()
	}
	return hostDir, client, cleanup
}

func TestWebDAVLoopbackRangeStreaming(t *testing.T) {
	_, client, cleanup := setupP2PVFS(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := mount.Mount(ctx, client, mount.Options{
		ShareName: "MountTest",
		Backend:   "webdav",
	})
	if err != nil {
		t.Fatalf("MountWebDAV: %v", err)
	}
	defer h.Unmount()

	req, _ := http.NewRequestWithContext(ctx, "GET", h.URL+"readme.txt", nil)
	req.Header.Set("Range", "bytes=6-14")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET range: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusPartialContent || string(body) != "from p2p " {
		t.Fatalf("unexpected range response: status=%d body=%q", resp.StatusCode, string(body))
	}
}

func TestNativeFUSEMountIfAvailable(t *testing.T) {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("/dev/fuse not available")
	}
	hostDir, client, cleanup := setupP2PVFS(t)
	defer cleanup()

	mntDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := mount.Mount(ctx, client, mount.Options{
		ShareName: "MountTest",
		Target:    mntDir,
	})
	if err != nil {
		t.Skipf("FUSE mount unavailable in this sandbox (%v)", err)
	}
	defer func() { _ = h.Unmount() }()

	// Read file straight from the mounted OS directory!
	got, err := os.ReadFile(filepath.Join(mntDir, "readme.txt"))
	if err != nil {
		t.Fatalf("ReadFile from mounted folder: %v", err)
	}
	if string(got) != "hello from p2p mount!" {
		t.Fatalf("unexpected mounted file content: %q", string(got))
	}

	// Write a new file into the mounted folder and verify it lands on the host!
	if err := os.WriteFile(filepath.Join(mntDir, "created_via_fuse.txt"), []byte("synced!"), 0o644); err != nil {
		t.Fatalf("WriteFile to mounted folder: %v", err)
	}
	hostBytes, err := os.ReadFile(filepath.Join(hostDir, "created_via_fuse.txt"))
	if err != nil || string(hostBytes) != "synced!" {
		t.Fatalf("host did not receive FUSE write: %q err=%v", string(hostBytes), err)
	}
}
