//go:build linux

package service

import (
	"strings"
	"testing"
)

func TestRenderSystemdUnit(t *testing.T) {
	u := RenderSystemdUnit(Config{
		BinaryPath: "/usr/local/bin/altdrive",
		DataDir:    "/var/lib/altdrive",
		ConfigPath: "/etc/altdrive/config.json",
		SystemWide: true,
	})
	for _, want := range []string{
		"ExecStart=/usr/local/bin/altdrive daemon --data-dir /var/lib/altdrive --config /etc/altdrive/config.json",
		"Restart=on-failure",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, u)
		}
	}
}
