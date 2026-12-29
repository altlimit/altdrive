// Package ui exposes the AltDrive Wails v3 bound service and desktop window/tray shell.
package ui

import (
	"context"

	"github.com/altlimit/altdrive/internal/cloud"
	"github.com/altlimit/altdrive/internal/daemon"
)

// DriveService is bound directly into the Wails v3 Vue 3 frontend (and also
// usable by an optional local dev HTTP bridge). Every method has typed structs
// so `wails3 generate bindings` produces strict TypeScript definitions.
type DriveService struct {
	d *daemon.Daemon
}

func NewDriveService(d *daemon.Daemon) *DriveService {
	return &DriveService{d: d}
}

func (s *DriveService) GetStatus() daemon.DeviceStatus {
	return s.d.Status()
}

func (s *DriveService) ListShares() []daemon.ShareSummary {
	return s.d.ListShares()
}

func (s *DriveService) ListMounts() []daemon.MountSummary {
	return s.d.ListMounts()
}

type ShareFolderRequest struct {
	RootDir  string `json:"root_dir"`
	Name     string `json:"name"`
	ReadOnly bool   `json:"read_only"`
}

func (s *DriveService) ShareFolder(req ShareFolderRequest) (*daemon.ShareSummary, error) {
	return s.d.ShareFolder(context.Background(), req.RootDir, req.Name, req.ReadOnly, ":0")
}

func (s *DriveService) StopShare(shareID string) error {
	return s.d.StopShare(shareID)
}

type PairAndMountRequest struct {
	Ticket  string `json:"ticket"`
	Target  string `json:"target"`
	Backend string `json:"backend,omitempty"`
}

func (s *DriveService) PairAndMount(req PairAndMountRequest) (*daemon.MountSummary, error) {
	return s.d.PairAndMount(context.Background(), req.Ticket, req.Target, req.Backend)
}

func (s *DriveService) Unmount(mountID string) error {
	return s.d.Unmount(mountID)
}

func (s *DriveService) UpdateCloudConfig(cfg cloud.Config) error {
	return s.d.UpdateCloudConfig(cfg)
}
