package main

import (
	"context"
	"errors"
	goruntime "runtime"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"rclone-gui/internal/autostart"
	"rclone-gui/internal/config"
	"rclone-gui/internal/desktop"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
)

type App struct {
	ctx         context.Context
	cancel      context.CancelFunc
	started     chan struct{}
	loaded      atomic.Bool
	service     *desktop.Service
	startupErr  error
	trayUpdates chan desktop.Status
}

func NewApp() *App {
	return &App{started: make(chan struct{}), trayUpdates: make(chan desktop.Status, 1)}
}

var refreshExecutableIcon = func() {}

func (app *App) startup(ctx context.Context) {
	refreshExecutableIcon()
	app.ctx, app.cancel = context.WithCancel(ctx)
	root, err := desktop.DefaultRoot()
	if err == nil {
		app.service, err = desktop.Open(app.ctx, root)
	}
	app.startupErr = err
	close(app.started)
	startTray(app)
	if err == nil {
		go app.publish()
		go app.service.Refresh()
	}
}

func (app *App) domReady(context.Context) {
	app.loaded.Store(true)
}

func (app *App) shutdown(context.Context) {
	<-app.started
	app.loaded.Store(false)
	app.cancel()
	if app.service != nil {
		app.service.Close()
	}
	stopTray()
}

func (app *App) publish() {
	for {
		select {
		case <-app.ctx.Done():
			return
		case <-app.service.Changed():
		}
		select {
		case <-app.ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
		status := app.service.Status()
		if app.loaded.Load() && app.ctx.Err() == nil {
			runtime.EventsEmit(app.ctx, "sync:status", status)
		}
		select {
		case <-app.trayUpdates:
		default:
		}
		select {
		case app.trayUpdates <- status:
		case <-app.ctx.Done():
			return
		}
	}
}

func (app *App) check() error {
	<-app.started
	if app.startupErr != nil {
		return app.startupErr
	}
	return app.ctx.Err()
}

func (app *App) GetStatus() desktop.Status {
	if err := app.check(); err != nil {
		return desktop.Status{State: "error", Description: "无法打开应用数据库，请检查目录权限或其他实例 · " + err.Error()}
	}
	return app.service.Status()
}

func (app *App) Activities(filter, query string, before uint64) (state.ActivityPage, error) {
	if err := app.check(); err != nil {
		return state.ActivityPage{}, err
	}
	return app.service.Activities(filter, query, before)
}

func (app *App) GetAutoStart() (autostart.State, error) {
	return autostart.Read()
}

func (app *App) SetAutoStart(enabled bool) (autostart.State, error) {
	return autostart.Set(enabled)
}

func (app *App) Preferences() (desktop.Preferences, error) {
	if err := app.check(); err != nil {
		return desktop.Preferences{}, err
	}
	return app.service.Preferences()
}

func (app *App) SaveSettings(settings config.Settings, login config.Login) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.SaveSettings(settings, login)
}

func (app *App) TestProxy(settings config.Settings, login config.Login) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.TestProxy(settings, login)
}

func (app *App) DetectRclone() error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.Refresh()
}

func (app *App) InstallRclone() error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.Install()
}

func (app *App) Unlock(secret string) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.Unlock(secret)
}

func (app *App) Providers() ([]rclone.Provider, error) {
	if err := app.check(); err != nil {
		return nil, err
	}
	return app.service.Providers()
}

func (app *App) BeginAuth(name, provider string, reconnect bool) (rclone.AuthStep, error) {
	if err := app.check(); err != nil {
		return rclone.AuthStep{}, err
	}
	return app.service.BeginAuth(name, provider, reconnect)
}

func (app *App) AnswerAuth(answer string) (rclone.AuthStep, error) {
	if err := app.check(); err != nil {
		return rclone.AuthStep{}, err
	}
	return app.service.AnswerAuth(answer)
}

func (app *App) CancelAuth() {
	if app.check() == nil {
		app.service.CancelAuth()
	}
}

func (app *App) CheckRemote(name, location string) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.CheckRemote(name, location)
}

func (app *App) DeleteRemote(name, provider, configPath string) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.DeleteRemote(name, provider, configPath)
}

func (app *App) SaveTask(request desktop.TaskRequest) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.SaveTask(request)
}

func (app *App) SetEnabled(id string, enabled bool) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.SetEnabled(id, enabled)
}

func (app *App) EditTask(id, name string, seconds int) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.EditTask(id, name, seconds)
}

func (app *App) DeleteTask(id string) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.DeleteTask(id)
}

func (app *App) TransferFile(request desktop.ManualRequest) error {
	if err := app.check(); err != nil {
		return err
	}
	return app.service.TransferFile(request)
}

func (app *App) CancelTransfer() {
	if app.check() == nil {
		app.service.CancelTransfer()
	}
}

func (app *App) SelectPath(kind string) (string, error) {
	if err := app.check(); err != nil {
		return "", err
	}
	switch kind {
	case "directory":
		return runtime.OpenDirectoryDialog(app.ctx, runtime.OpenDialogOptions{Title: "选择同步目录", CanCreateDirectories: true})
	case "binary":
		options := runtime.OpenDialogOptions{Title: "选择 Rclone 可执行程序"}
		if goruntime.GOOS == "windows" {
			options.Filters = []runtime.FileFilter{{DisplayName: "Rclone", Pattern: "*.exe"}}
		}
		return runtime.OpenFileDialog(app.ctx, options)
	case "config":
		return runtime.OpenFileDialog(app.ctx, runtime.OpenDialogOptions{Title: "选择 Rclone 配置", Filters: []runtime.FileFilter{{DisplayName: "Rclone 配置", Pattern: "*.conf"}}})
	case "upload":
		return runtime.OpenFileDialog(app.ctx, runtime.OpenDialogOptions{Title: "选择要上传的文件"})
	case "download":
		return runtime.SaveFileDialog(app.ctx, runtime.SaveDialogOptions{Title: "选择保存位置", CanCreateDirectories: true})
	}
	return "", errors.New("未知的文件选择方式")
}

func (app *App) OpenHelp(topic string) error {
	if err := app.check(); err != nil {
		return err
	}
	links := map[string]string{
		"download": "https://rclone.org/downloads/", "install": "https://rclone.org/install/",
		"config": "https://rclone.org/docs/#configure", "drive": "https://rclone.org/drive/",
		"s3": "https://rclone.org/s3/", "pikpak": "https://rclone.org/pikpak/", "providers": "https://rclone.org/overview/",
	}
	address := links[topic]
	if topic == "oauth" {
		var err error
		address, err = app.service.AuthURL()
		if err != nil {
			return err
		}
	}
	if address == "" {
		return errors.New("没有匹配的帮助页面")
	}
	runtime.BrowserOpenURL(app.ctx, address)
	return nil
}

func (app *App) ShowWindow() {
	<-app.started
	runtime.WindowUnminimise(app.ctx)
	runtime.WindowShow(app.ctx)
}

func (app *App) Quit() {
	<-app.started
	runtime.Quit(app.ctx)
}
