package main

import (
	"context"
	"sync"

	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type Status struct {
	State        string `json:"state"`
	Description  string `json:"description"`
	TaskCount    int    `json:"taskCount"`
	ActiveTasks  int    `json:"activeTasks"`
	RecentChange string `json:"recentChange"`
}

type App struct {
	mu       sync.RWMutex
	ctx      context.Context
	status   Status
	quitting bool
	trayDone chan struct{}
}

func NewApp() *App {
	return &App{
		status: Status{
			State:       "idle",
			Description: "同步引擎尚未配置任务",
		},
		trayDone: make(chan struct{}),
	}
}

func (app *App) startup(ctx context.Context) {
	app.mu.Lock()
	app.ctx = ctx
	app.mu.Unlock()
	go app.runTray()
}

func (app *App) beforeClose(ctx context.Context) bool {
	app.mu.RLock()
	quitting := app.quitting
	app.mu.RUnlock()
	if quitting {
		return false
	}
	runtime.WindowHide(ctx)
	return true
}

func (app *App) shutdown(context.Context) {
	select {
	case <-app.trayDone:
	default:
		close(app.trayDone)
	}
	systray.Quit()
}

func (app *App) GetStatus() Status {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return app.status
}

func (app *App) ShowWindow() {
	app.mu.RLock()
	ctx := app.ctx
	app.mu.RUnlock()
	if ctx != nil {
		runtime.WindowShow(ctx)
	}
}

func (app *App) Quit() {
	app.mu.Lock()
	app.quitting = true
	ctx := app.ctx
	app.mu.Unlock()
	systray.Quit()
	if ctx != nil {
		runtime.Quit(ctx)
	}
}

func (app *App) runTray() {
	systray.Run(func() {
		systray.SetIcon(makeTrayIcon())
		systray.SetTooltip("Rclone Sync · 自动同步")
		statusItem := systray.AddMenuItem("同步服务已启动", "同步任务状态")
		statusItem.Disable()
		systray.AddSeparator()
		openItem := systray.AddMenuItem("打开同步面板", "查看任务和传输状态")
		quitItem := systray.AddMenuItem("退出程序", "停止后台同步并退出")
		go app.handleTrayActions(openItem, quitItem)
	}, func() {})
}

func (app *App) handleTrayActions(openItem, quitItem *systray.MenuItem) {
	for {
		select {
		case <-app.trayDone:
			return
		case <-openItem.ClickedCh:
			app.ShowWindow()
		case <-quitItem.ClickedCh:
			app.Quit()
			return
		}
	}
}
