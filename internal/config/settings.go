package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

type ProxyMode string

const (
	ProxyModeSystem ProxyMode = "system"
	ProxyModeCustom ProxyMode = "custom"
)

type Settings struct {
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
	if settings.MaxParallelTasks < 1 || settings.MaxParallelTasks > 32 {
		return errors.New("parallel task count must be between 1 and 32")
	}
	if settings.TransfersPerTask < 1 || settings.TransfersPerTask > 64 {
		return errors.New("transfers per task must be between 1 and 64")
	}
	if settings.CheckersPerTask < 1 || settings.CheckersPerTask > 64 {
		return errors.New("checkers per task must be between 1 and 64")
	}
	return settings.Proxy.Validate()
}

func (proxy ProxySetting) Validate() error {
	switch proxy.Mode {
	case ProxyModeSystem:
		if proxy.URL != "" {
			return errors.New("system proxy mode cannot include a custom URL")
		}
	case ProxyModeCustom:
		parsed, err := url.Parse(strings.TrimSpace(proxy.URL))
		if err != nil {
			return fmt.Errorf("invalid proxy URL: %w", err)
		}
		if parsed.User != nil {
			return errors.New("proxy credentials must be stored in the OS credential vault, not in the URL")
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return errors.New("proxy URL scheme must be http, https, socks5, or socks5h")
		}
		if parsed.Hostname() == "" {
			return errors.New("proxy URL must include a host")
		}
		if (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return errors.New("proxy URL cannot include a path, query, or fragment")
		}
		if port := parsed.Port(); port != "" {
			portNumber, err := strconv.Atoi(port)
			if err != nil || portNumber < 1 || portNumber > 65535 {
				return errors.New("proxy port must be between 1 and 65535")
			}
		}
	default:
		return fmt.Errorf("unsupported proxy mode %q", proxy.Mode)
	}
	return nil
}

func (settings Settings) MaximumConcurrentTransfers() int {
	return settings.MaxParallelTasks * settings.TransfersPerTask
}
