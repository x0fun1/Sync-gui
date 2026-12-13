package main

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"runtime"
	"strings"

	"fyne.io/systray"

	"rclone-gui/internal/desktop"
)

//go:embed frontend/dist/tray.png
var trayImage []byte

func trayIcon() []byte {
	if runtime.GOOS != "windows" {
		return trayImage
	}
	icon := make([]byte, 22, len(trayImage)+22)
	icon[2], icon[4] = 1, 1
	icon[6], icon[7] = 48, 48
	binary.LittleEndian.PutUint16(icon[10:12], 1)
	binary.LittleEndian.PutUint16(icon[12:14], 32)
	binary.LittleEndian.PutUint32(icon[14:18], uint32(len(trayImage)))
	binary.LittleEndian.PutUint32(icon[18:22], 22)
	return append(icon, trayImage...)
}

var startTray = func(app *App) {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		systray.Run(app.trayReady, func() {})
	}()
}

var stopTray = systray.Quit

func trayText(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	chars := []rune(value)
	if len(chars) > 48 {
		return string(chars[:47]) + "…"
	}
	return value
}

func (app *App) trayReady() {
	systray.SetIcon(trayIcon())
	headline := systray.AddMenuItem("Rclone Sync", "")
	headline.Disable()
	detail := systray.AddMenuItem("正在检测 Rclone", "")
	detail.Disable()
	systray.AddSeparator()
	openItem := systray.AddMenuItem("打开同步面板", "")
	quitItem := systray.AddMenuItem("退出程序", "")
	update := func(status desktop.Status) {
		label := trayText(status.Description)
		headline.SetTitle(label)
		systray.SetTooltip("Rclone Sync · " + label)
		line := fmt.Sprintf("共 %d 个任务 · %d 个运行中", len(status.Tasks), len(status.Running))
		if len(status.Active) > 0 {
			for _, item := range status.Active {
				action := map[string]string{"upload": "上传", "download": "下载", "deleteRemote": "同步删除", "deleteLocal": "同步删除"}[item.Action]
				line = action + " · " + item.Path
				break
			}
		} else if len(status.Queue) > 0 {
			line = "待处理 · " + status.Queue[0].Path
			if status.Queue[0].Action == "confirming" {
				line = "等待确认 · " + status.Queue[0].Path
			}
		} else if len(status.History) > 0 && status.History[0].Path != "" {
			line = "最近 · " + status.History[0].Path
		}
		detail.SetTitle(trayText(line))
	}
	update(app.GetStatus())
	go func() {
		for {
			select {
			case <-app.ctx.Done():
				return
			case status := <-app.trayUpdates:
				update(status)
			case <-openItem.ClickedCh:
				app.ShowWindow()
			case <-quitItem.ClickedCh:
				app.Quit()
				return
			}
		}
	}()
}
