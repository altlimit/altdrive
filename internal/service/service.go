// Package service installs, uninstalls, and queries native OS boot/login
// background services for `altdrive daemon` across Linux, macOS, and Windows.
package service

import (
	"fmt"
	"os"
	"path/filepath"
)

// Config controls how the background boot service is installed.
type Config struct {
	BinaryPath string // Path to the altdrive executable (defaults to os.Executable())
	DataDir    string // AltDrive config/key directory
	ConfigPath string // Explicit config.json path (optional)
	SystemWide bool   // Linux only: install under /etc/systemd/system instead of ~/.config/systemd/user
}

// Status describes the installed boot service state.
type Status struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Manager   string `json:"manager"` // "systemd-user", "systemd-system", "launchd", "schtasks"
	UnitPath  string `json:"unit_path"`
	Detail    string `json:"detail,omitempty"`
}

func normalize(cfg Config) (Config, error) {
	if cfg.BinaryPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return cfg, fmt.Errorf("service: locate executable: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		cfg.BinaryPath = exe
	}
	return cfg, nil
}

// DaemonArgs returns the exact CLI arguments the OS service invokes on boot.
func DaemonArgs(cfg Config) []string {
	args := []string{"daemon"}
	if cfg.DataDir != "" {
		args = append(args, "--data-dir", cfg.DataDir)
	}
	if cfg.ConfigPath != "" {
		args = append(args, "--config", cfg.ConfigPath)
	}
	return args
}

// Install registers and starts the OS boot service.
func Install(cfg Config) (Status, error) {
	c, err := normalize(cfg)
	if err != nil {
		return Status{}, err
	}
	return installPlatform(c)
}

// Uninstall stops and removes the OS boot service.
func Uninstall(cfg Config) error {
	c, err := normalize(cfg)
	if err != nil {
		return err
	}
	return uninstallPlatform(c)
}

// QueryStatus reports whether the OS boot service is installed and running.
func QueryStatus(cfg Config) (Status, error) {
	c, err := normalize(cfg)
	if err != nil {
		return Status{}, err
	}
	return statusPlatform(c)
}
