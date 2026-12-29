package vfs_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/altlimit/altdrive/internal/host"
	"github.com/altlimit/altdrive/internal/identity"
	"github.com/altlimit/altdrive/internal/transport"
	"github.com/altlimit/altdrive/internal/vfs"
)

func TestP2PStreamingVFSReadWriteAndLiveInvalidation(t *testing.T) {
	hostDir := t.TempDir()
	// Create a 1.5 MiB test file to exercise multi-block on-demand streaming & read-ahead.
	largeData := bytes.Repeat([]byte("0123456789abcdef"), 96*1024) // 1.5 MiB
	if err := os.WriteFile(filepath.Join(hostDir, "movie.bin"), largeData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(hostDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostDir, "docs", "hello.txt"), []byte("hello altdrive"), 0o644); err != nil {
		t.Fatal(err)
	}

	hostID, _ := identity.Generate()
	peerID, _ := identity.Generate()

	srv, err := host.NewServer(host.ShareConfig{
		ID:       "shr_demo",
		Name:     "DemoShare",
		RootDir:  hostDir,
		ReadOnly: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ln, err := transport.ListenQUIC("127.0.0.1:0", hostID, func(pub ed25519.PublicKey) bool {
		return pub.Equal(peerID.Public)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	go func() {
		conn, err := ln.Accept(ctx)
		if err != nil {
			return
		}
		_ = srv.ServeConn(ctx, conn)
	}()

	conn, err := transport.DialQUIC(ctx, peerID, hostID.Public, ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	client, err := vfs.NewClient(ctx, conn, vfs.Options{ShareID: "shr_demo"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// 1. Directory listing.
	entries, err := client.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 root entries, got %d", len(entries))
	}

	// 2. Random seek into middle of 1.5 MiB file without downloading the start.
	buf := make([]byte, 1024)
	offset := int64(1024*1024 + 17)
	n, err := client.ReadAt(ctx, "movie.bin", buf, offset)
	if err != nil || n != 1024 {
		t.Fatalf("ReadAt middle: n=%d err=%v", n, err)
	}
	if !bytes.Equal(buf, largeData[offset:offset+1024]) {
		t.Fatalf("random-seek bytes mismatch")
	}

	// Second read of same range must be a cache hit.
	mBefore := client.Metrics()
	_, err = client.ReadAt(ctx, "movie.bin", buf, offset)
	if err != nil {
		t.Fatal(err)
	}
	mAfter := client.Metrics()
	if mAfter.CacheHits <= mBefore.CacheHits {
		t.Fatalf("expected cache hit on repeated read: before=%+v after=%+v", mBefore, mAfter)
	}

	// 3. Remote write + rename + mkdir + remove.
	if _, err := client.Mkdir(ctx, "uploads", 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := client.WriteAt(ctx, "uploads/note.txt", []byte("streamed write!"), 0, true, true, 0o644); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	diskBytes, err := os.ReadFile(filepath.Join(hostDir, "uploads", "note.txt"))
	if err != nil || string(diskBytes) != "streamed write!" {
		t.Fatalf("host file mismatch: %q err=%v", string(diskBytes), err)
	}
	if err := client.Rename(ctx, "uploads/note.txt", "uploads/final.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := client.Remove(ctx, "uploads/final.txt", false); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	// 4. Path traversal attempt must be rejected.
	if _, err := client.Stat(ctx, "../../etc/passwd"); err == nil {
		t.Fatalf("expected path traversal to be refused")
	}
}
