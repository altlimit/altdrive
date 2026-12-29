// Package mount exposes a remote streaming vfs.Client as a native OS folder
// or drive across Linux (/dev/fuse), macOS (loopback mount), and Windows.
package mount

import (
	"context"

	"github.com/altlimit/altdrive/internal/vfs"
)

// Handle represents an active mounted virtual drive or folder.
type Handle struct {
	Target  string // Mount folder path (or drive letter e.g. "Z:" on Windows)
	Backend string // "fuse", "webdav-loopback", "nfs-loopback", "winfsp"
	URL     string // Local loopback URL when applicable
	Unmount func() error
}

// Options configures how a share is mounted locally.
type Options struct {
	ShareName string
	Target    string // Mount directory path (or drive letter on Windows)
	ReadOnly  bool
	Backend   string // "", "auto", "fuse", "webdav"
}

// Mount mounts client onto opts.Target using the best native backend for the
// current OS (falling back to pure-Go loopback when requested or required).
func Mount(ctx context.Context, client *vfs.Client, opts Options) (*Handle, error) {
	if opts.Backend == "webdav" {
		return MountWebDAV(ctx, client, opts)
	}
	return mountPlatform(ctx, client, opts)
}
