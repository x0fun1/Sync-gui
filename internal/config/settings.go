package config

import (
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

type ProxyMode string

const (
	ProxyModeSystem ProxyMode = "system"
	ProxyModeCustom ProxyMode = "custom"
)

type Settings struct {
	BinaryPath       string       `json:"binaryPath"`
	ConfigPath       string       `json:"configPath"`
	MaxParallelTasks int          `json:"maxParallelTasks"`
	TransfersPerTask int          `json:"transfersPerTask"`
	CheckersPerTask  int          `json:"checkersPerTask"`
	Proxy            ProxySetting `json:"proxy"`
}

type ProxySetting struct {
	Mode          ProxyMode `json:"mode"`
	URL           string    `json:"url,omitempty"`
	CredentialRef string    `json:"credentialRef,omitempty"`
	BypassHosts   []string  `json:"bypassHosts,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{
		MaxParallelTasks: 1,
		TransfersPerTask: 4,
		CheckersPerTask:  4,
		Proxy: ProxySetting{
			Mode: ProxyModeSystem,
		},
	}
}

func (settings Settings) Validate() error {
	for _, location := range []string{settings.BinaryPath, settings.ConfigPath} {
		if location != "" && (!filepath.IsAbs(location) || strings.ContainsAny(location, "\x00\r\n")) {
			return errors.New("请使用 Rclone 程序和配置文件的绝对路径")
		}
	}
	if settings.MaxParallelTasks < 1 || settings.MaxParallelTasks > 32 {
		return errors.New("同时运行的任务数应在 1 到 32 之间")
	}
	if settings.TransfersPerTask < 1 || settings.TransfersPerTask > 64 {
		return errors.New("每个任务的文件传输并发应在 1 到 64 之间")
	}
	if settings.CheckersPerTask < 1 || settings.CheckersPerTask > 64 {
		return errors.New("检查并发应在 1 到 64 之间")
	}
	return settings.Proxy.Validate()
}

func (proxy ProxySetting) Validate() error {
	switch proxy.Mode {
	case ProxyModeSystem:
		if proxy.URL != "" || len(proxy.BypassHosts) != 0 || proxy.CredentialRef != "" {
			return errors.New("跟随系统代理时不能指定自定义代理参数")
		}
	case ProxyModeCustom:
		parsed, err := url.Parse(strings.TrimSpace(proxy.URL))
		if err != nil || strings.TrimSpace(proxy.URL) != proxy.URL || strings.HasSuffix(parsed.Host, ":") {
			return errors.New("代理地址格式无效")
		}
		if parsed.User != nil {
			return errors.New("请在单独的账号和密码栏填写代理凭据")
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return errors.New("代理地址须以 http://、https://、socks5:// 或 socks5h:// 开头")
		}
		if parsed.Hostname() == "" {
			return errors.New("请填写代理服务器地址")
		}
		if (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
			return errors.New("代理地址不能包含路径、查询或片段")
		}
		if port := parsed.Port(); port != "" {
			portNumber, err := strconv.Atoi(port)
			if err != nil || portNumber < 1 || portNumber > 65535 {
				return errors.New("代理端口应在 1 到 65535 之间")
			}
		} else if strings.HasPrefix(parsed.Scheme, "socks") {
			return errors.New("请填写 SOCKS5 代理端口")
		}
		for _, host := range proxy.BypassHosts {
			if host == "" || strings.ContainsAny(host, " ,;\t\r\n@") || strings.Contains(host, "://") || host == "*" {
				return errors.New("绕过列表只能包含主机、域名或网段，不能绕过全部流量")
			}
		}
	default:
		return errors.New("请选择跟随系统或自定义代理")
	}
	return nil
}

func (settings Settings) MaximumConcurrentTransfers() int {
	return settings.MaxParallelTasks * settings.TransfersPerTask
}
