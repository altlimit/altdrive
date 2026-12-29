//go:build darwin

package mount

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/altlimit/altdrive/internal/vfs"
)

// mountPlatform on macOS runs a zero-kext loopback server and mounts it onto
// the user's chosen folder using macOS's built-in mount_webdav (with NFSv3/FUSE-T
// planned as pluggable backends).
func mountPlatform(ctx context.Context, client *vfs.Client, opts Options) (*Handle, error) {
	h, err := MountWebDAV(ctx, client, opts)
	if err != nil {
		return nil, err
	}
	if opts.Target == "" {
		return h, nil
	}
	if err := os.MkdirAll(opts.Target, 0o755); err != nil {
		_ = h.Unmount()
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "mount_webdav", "-i", h.URL, opts.Target)
	if out, err := cmd.CombinedOutput(); err != nil {
		// Keep loopback URL running even if Finder/mount_webdav needs user interaction.
		h.Backend = "webdav-loopback"
		return h, fmt.Errorf("mount: mount_webdav failed (%s): %w (loopback active at %s)", string(out), err, h.URL)
	}
	prevUnmount := h.Unmount
	h.Backend = "macos-webdav"
	h.Unmount = func() error {
		_ = exec.Command("umount", opts.Target).Run()
		return prevUnmount()
	}
	return h, nil
}
