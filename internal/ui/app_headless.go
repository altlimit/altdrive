//go:build headless

package ui

import (
	"errors"

	"github.com/altlimit/altdrive/internal/daemon"
)

// RunDesktop is unavailable in `-tags headless` server builds (zero-CGo static binary).
func RunDesktop(_ *daemon.Daemon) error {
	return errors.New("altdrive was compiled with -tags headless (no desktop UI); use CLI commands `altdrive share`, `altdrive mount`, or `altdrive status`")
}
