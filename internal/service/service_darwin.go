//go:build darwin

package service

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const launchdLabel = "net.altengine.altdrive"

// RenderLaunchdPlist builds the macOS LaunchAgent plist for auto-start on login/boot.
func RenderLaunchdPlist(cfg Config) string {
	args := append([]string{cfg.BinaryPath}, DaemonArgs(cfg)...)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>` + launchdLabel + `</string>
  <key>ProgramArguments</key>
  <array>
`)
	for _, a := range args {
		b.WriteString("    <string>")
		_ = xml.EscapeText(&b, []byte(a))
		b.WriteString("</string>\n")
	}
	b.WriteString(`  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`)
	return b.String()
}

func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"), nil
}

func installPlatform(cfg Config) (Status, error) {
	path, err := plistPath()
	if err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Status{}, err
	}
	if err := os.WriteFile(path, []byte(RenderLaunchdPlist(cfg)), 0o644); err != nil {
		return Status{}, err
	}
	uid := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", uid, path).Run()
	var detail string
	if out, err := exec.Command("launchctl", "bootstrap", uid, path).CombinedOutput(); err != nil {
		detail = strings.TrimSpace(string(out))
	}
	return Status{
		Installed: true,
		Running:   detail == "",
		Manager:   "launchd",
		UnitPath:  path,
		Detail:    detail,
	}, nil
}

func uninstallPlatform(_ Config) error {
	path, err := plistPath()
	if err != nil {
		return err
	}
	uid := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", uid, path).Run()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func statusPlatform(_ Config) (Status, error) {
	path, err := plistPath()
	if err != nil {
		return Status{}, err
	}
	_, statErr := os.Stat(path)
	installed := statErr == nil
	running := false
	if installed {
		err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)).Run()
		running = err == nil
	}
	return Status{
		Installed: installed,
		Running:   running,
		Manager:   "launchd",
		UnitPath:  path,
	}, nil
}
