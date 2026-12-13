package main

import (
	"embed"
	"log"
	"os"

	"rclone-gui/internal/autostart"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
)

//go:embed all:frontend/dist
var frontendAssets embed.FS

func main() {
	app := NewApp()
	err := wails.Run(&options.App{
		Title:             "Rclone Sync",
		Width:             1130,
		Height:            765,
		MinWidth:          860,
		MinHeight:         560,
		AssetServer:       &assetserver.Options{Assets: frontendAssets},
		OnStartup:         app.startup,
		HideWindowOnClose: true,
		StartHidden:       autostart.Background(os.Args[1:]),
		OnDomReady:        app.domReady,
		OnShutdown:        app.shutdown,
		Bind:              []interface{}{app},
		BackgroundColour:  options.NewRGB(247, 249, 252),
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "734d1853-f2be-48be-8e6f-a44bd3608e57",
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				if !autostart.Background(data.Args) {
					app.ShowWindow()
				}
			},
		},
		Mac: &mac.Options{About: &mac.AboutInfo{Title: "Rclone Sync", Message: "双向文件夹同步", Icon: trayImage}},
	})
	if err != nil {
		log.Fatal(err)
	}
}
