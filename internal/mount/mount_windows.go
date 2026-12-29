//go:build windows

package mount

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/altlimit/altdrive/internal/vfs"
)

// mountPlatform on Windows launches the pure-Go loopback WebDAV server and,
// when opts.Target is a drive letter like "Z:", maps it via `net use` without
// requiring admin privileges or third-party kernel drivers. (WinFsp / CFAPI
// native drivers plug in here as higher-performance backends.)
func mountPlatform(ctx context.Context, client *vfs.Client, opts Options) (*Handle, error) {
	h, err := MountWebDAV(ctx, client, opts)
	if err != nil {
		return nil, err
	}
	target := strings.TrimSpace(opts.Target)
	if len(target) == 2 && target[1] == ':' {
		cmd := exec.CommandContext(ctx, "net", "use", target, h.URL, "/persistent:no")
		if out, err := cmd.CombinedOutput(); err != nil {
			return h, fmt.Errorf("mount: net use %s failed (%s): %w (loopback active at %s)", target, string(out), err, h.URL)
		}
		prevUnmount := h.Unmount
		h.Backend = "windows-webdav"
		h.Unmount = func() error {
			_ = exec.Command("net", "use", target, "/delete", "/y").Run()
			return prevUnmount()
		}
	}
	return h, nil
}
