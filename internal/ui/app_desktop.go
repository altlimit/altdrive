//go:build !headless

package ui

import (
	"embed"
	"io/fs"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/altlimit/altdrive/internal/daemon"
)

//go:embed all:dist
var assets embed.FS

// RunDesktop launches the Wails v3 desktop application with native system tray
// and Vue 3 management window. Closing the window hides it to the tray so
// active P2P shares and mounted drives remain online.
func RunDesktop(d *daemon.Daemon) error {
	svc := NewDriveService(d)
	distFS, err := fs.Sub(assets, "dist")
	if err != nil {
		return err
	}

	app := application.New(application.Options{
		Name:        "AltDrive",
		Description: "Open-source P2P folder sharing & virtual drive by AltEngine",
		Services: []application.Service{
			application.NewService(svc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(distFS),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
	})

	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "AltDrive — P2P Virtual Drive",
		Width:            1040,
		Height:           720,
		MinWidth:         780,
		MinHeight:        540,
		BackgroundColour: application.NewRGB(13, 17, 23),
		URL:              "/",
	})

	tray := app.SystemTray.New()
	tray.SetLabel("AltDrive")
	menu := app.NewMenu()
	menu.Add("Open AltDrive").OnClick(func(_ *application.Context) {
		win.Show()
		win.Focus()
	})
	menu.AddSeparator()
	menu.Add("Quit AltDrive").OnClick(func(_ *application.Context) {
		d.Shutdown()
		app.Quit()
	})
	tray.SetMenu(menu)
	tray.AttachWindow(win).WindowOffset(5)

	return app.Run()
}
