//go:build linux

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const systemdUnitName = "altdrive.service"

// RenderSystemdUnit produces the systemd unit file contents for altdrive daemon.
func RenderSystemdUnit(cfg Config) string {
	execParts := append([]string{quoteSystemd(cfg.BinaryPath)}, quoteSlice(DaemonArgs(cfg))...)
	wantedBy := "default.target"
	if cfg.SystemWide {
		wantedBy = "multi-user.target"
	}
	return fmt.Sprintf(`[Unit]
Description=AltDrive P2P Virtual Drive Daemon
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=%s
`, strings.Join(execParts, " "), wantedBy)
}

func unitPath(cfg Config) (string, error) {
	if cfg.SystemWide {
		return filepath.Join("/etc/systemd/system", systemdUnitName), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", systemdUnitName), nil
}

func installPlatform(cfg Config) (Status, error) {
	path, err := unitPath(cfg)
	if err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Status{}, fmt.Errorf("service: mkdir systemd dir: %w", err)
	}
	if err := os.WriteFile(path, []byte(RenderSystemdUnit(cfg)), 0o644); err != nil {
		return Status{}, fmt.Errorf("service: write %s: %w", path, err)
	}

	mgr := "systemd-user"
	base := []string{"--user"}
	if cfg.SystemWide {
		mgr = "systemd-system"
		base = nil
	}

	// Best-effort enable & start (in containers without systemd running, still return the written unit path).
	var detail string
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", append(base, "daemon-reload")...).Run()
		if out, err := exec.Command("systemctl", append(base, "enable", "--now", systemdUnitName)...).CombinedOutput(); err != nil {
			detail = fmt.Sprintf("unit written to %s, but systemctl enable --now returned: %s", path, strings.TrimSpace(string(out)))
		} else if !cfg.SystemWide {
			// Best-effort linger so user service starts on boot before interactive login.
			if user := os.Getenv("USER"); user != "" {
				_ = exec.Command("loginctl", "enable-linger", user).Run()
			}
		}
	} else {
		detail = fmt.Sprintf("unit written to %s (systemctl not found on PATH)", path)
	}

	st, _ := statusPlatform(cfg)
	st.Installed = true
	st.Manager = mgr
	st.UnitPath = path
	if detail != "" {
		st.Detail = detail
	}
	return st, nil
}

func uninstallPlatform(cfg Config) error {
	path, err := unitPath(cfg)
	if err != nil {
		return err
	}
	base := []string{"--user"}
	if cfg.SystemWide {
		base = nil
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", append(base, "disable", "--now", systemdUnitName)...).Run()
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", append(base, "daemon-reload")...).Run()
	}
	return nil
}

func statusPlatform(cfg Config) (Status, error) {
	path, err := unitPath(cfg)
	if err != nil {
		return Status{}, err
	}
	mgr := "systemd-user"
	base := []string{"--user"}
	if cfg.SystemWide {
		mgr = "systemd-system"
		base = nil
	}
	_, statErr := os.Stat(path)
	installed := statErr == nil
	running := false
	if installed {
		if _, err := exec.LookPath("systemctl"); err == nil {
			out, err := exec.Command("systemctl", append(base, "is-active", systemdUnitName)...).Output()
			running = err == nil && strings.TrimSpace(string(out)) == "active"
		}
	}
	return Status{
		Installed: installed,
		Running:   running,
		Manager:   mgr,
		UnitPath:  path,
	}, nil
}

func quoteSystemd(s string) string {
	if strings.ContainsAny(s, " \t\"'") {
		return fmt.Sprintf("%q", s)
	}
	return s
}

func quoteSlice(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = quoteSystemd(s)
	}
	return out
}
