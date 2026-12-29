//go:build windows

package service

import (
	"fmt"
	"os/exec"
	"strings"
)

const winTaskName = "AltDrive"

func buildWinCommand(cfg Config) string {
	parts := make([]string, 0, 1+len(DaemonArgs(cfg)))
	parts = append(parts, fmt.Sprintf(`"%s"`, cfg.BinaryPath))
	for _, a := range DaemonArgs(cfg) {
		if strings.ContainsAny(a, " \t") {
			parts = append(parts, fmt.Sprintf(`"%s"`, a))
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}

// installPlatform registers a logon scheduled task so AltDrive starts in the
// user's interactive desktop session (required on Windows for mapped drives
// like Z: to appear in File Explorer, without requiring UAC admin elevation).
func installPlatform(cfg Config) (Status, error) {
	tr := buildWinCommand(cfg)
	out, err := exec.Command("schtasks", "/Create", "/SC", "ONLOGON", "/TN", winTaskName, "/TR", tr, "/F").CombinedOutput()
	if err != nil {
		return Status{}, fmt.Errorf("service: schtasks create failed (%s): %w", strings.TrimSpace(string(out)), err)
	}
	// Start immediately in background as well.
	_ = exec.Command("schtasks", "/Run", "/TN", winTaskName).Run()
	return Status{
		Installed: true,
		Running:   true,
		Manager:   "schtasks",
		UnitPath:  winTaskName,
		Detail:    tr,
	}, nil
}

func uninstallPlatform(_ Config) error {
	_ = exec.Command("schtasks", "/End", "/TN", winTaskName).Run()
	out, err := exec.Command("schtasks", "/Delete", "/TN", winTaskName, "/F").CombinedOutput()
	if err != nil && !strings.Contains(strings.ToLower(string(out)), "cannot find") {
		return fmt.Errorf("service: schtasks delete failed (%s): %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func statusPlatform(_ Config) (Status, error) {
	out, err := exec.Command("schtasks", "/Query", "/TN", winTaskName, "/FO", "LIST").CombinedOutput()
	if err != nil {
		return Status{Installed: false, Manager: "schtasks", UnitPath: winTaskName}, nil
	}
	text := string(out)
	return Status{
		Installed: true,
		Running:   strings.Contains(text, "Running"),
		Manager:   "schtasks",
		UnitPath:  winTaskName,
	}, nil
}
