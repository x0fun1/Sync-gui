package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"rclone-gui/internal/config"
	"rclone-gui/internal/rclone"
)

type Preferences struct {
	Settings       config.Settings `json:"settings"`
	HasCredentials bool            `json:"hasCredentials"`
}

func (service *Service) Preferences() (Preferences, error) {
	settings, err := service.store.Settings()
	if err != nil {
		return Preferences{}, err
	}
	saved := settings.Proxy.CredentialRef != ""
	settings.Proxy.CredentialRef = ""
	return Preferences{Settings: settings, HasCredentials: saved}, nil
}

func (service *Service) resolveSettings(settings config.Settings, login config.Login) (config.Settings, config.Route, error) {
	settings.BinaryPath = strings.TrimSpace(settings.BinaryPath)
	settings.ConfigPath = strings.TrimSpace(settings.ConfigPath)
	settings.Proxy.CredentialRef = ""
	if err := settings.Validate(); err != nil {
		return settings, config.Route{}, err
	}
	if settings.BinaryPath != "" && !rclone.ValidBinary(settings.BinaryPath) {
		return settings, config.Route{}, errors.New("请选择名为 rclone 或 rclone.exe 的程序")
	}
	if settings.ConfigPath != "" && !strings.EqualFold(filepath.Ext(settings.ConfigPath), ".conf") {
		return settings, config.Route{}, errors.New("请选择 Rclone 的 .conf 文件")
	}
	old := service.settings.Proxy
	if settings.Proxy.Mode == config.ProxyModeCustom && !login.Clear && login.User == "" && login.Secret == "" && settings.Proxy.URL == old.URL {
		settings.Proxy.CredentialRef = old.CredentialRef
		var err error
		login, err = config.ReadLogin(old.CredentialRef)
		if err != nil {
			return settings, config.Route{}, err
		}
	}
	if settings.Proxy.Mode == config.ProxyModeSystem || login.Clear {
		login = config.Login{}
	}
	route, err := config.Resolve(settings.Proxy, login)
	return settings, route, err
}

func (service *Service) TestProxy(settings config.Settings, login config.Login) error {
	service.ops.Lock()
	_, route, err := service.resolveSettings(settings, login)
	service.ops.Unlock()
	if err != nil {
		return err
	}
	return route.Test(service.ctx)
}

func (service *Service) SaveSettings(settings config.Settings, login config.Login) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	prepared, _, err := service.resolveSettings(settings, login)
	if err != nil {
		return err
	}
	if prepared.BinaryPath != "" && prepared.BinaryPath != service.settings.BinaryPath {
		if file, err := os.Stat(prepared.BinaryPath); err != nil || !file.Mode().IsRegular() {
			return errors.New("所选的 Rclone 程序不存在")
		}
	}
	if prepared.Proxy.Mode == config.ProxyModeCustom && !login.Clear && login.User != "" {
		prepared.Proxy.CredentialRef, err = config.StoreLogin(login)
		if err != nil {
			return err
		}
	}
	old := service.settings
	if err := service.store.SaveSettings(prepared); err != nil {
		if prepared.Proxy.CredentialRef != old.Proxy.CredentialRef {
			config.RemoveLogin(prepared.Proxy.CredentialRef)
		}
		return err
	}
	if prepared.Proxy.CredentialRef != old.Proxy.CredentialRef {
		config.RemoveLogin(old.Proxy.CredentialRef)
	}
	if old.ConfigPath != prepared.ConfigPath || old.BinaryPath != prepared.BinaryPath {
		service.unlock = ""
	}
	service.settings = prepared
	service.reconfigure()
	service.record("settings", "", "", "设置已保存并生效")
	return nil
}

func (service *Service) Install() error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	_, route, err := service.resolveSettings(service.settings, config.Login{})
	if err != nil {
		return err
	}
	service.busy("正在下载安装 Rclone")
	service.stopAll()
	defer service.reconfigure()
	defer func() { service.mu.Lock(); service.view.Download = -1; service.mu.Unlock() }()
	path, err := rclone.Install(service.ctx, service.root, route.Transport(), func(percent int) {
		service.mu.Lock()
		service.view.Download = percent
		service.mu.Unlock()
		service.notify()
	})
	if err != nil {
		return err
	}
	settings := service.settings
	settings.BinaryPath = path
	if err := service.store.SaveSettings(settings); err != nil {
		return err
	}
	service.settings = settings
	service.record("install", "", "", "已校验并安装 Rclone "+rclone.DownloadVersion)
	return nil
}
