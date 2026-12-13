package config

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func init() {
	platformRoute = windowsRoute
}

func windowsRoute() (Route, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return Route{}, nil
	}
	if err != nil {
		return Route{}, errors.New("无法读取 Windows 系统代理设置")
	}
	defer key.Close()
	enabled, _, _ := key.GetIntegerValue("ProxyEnable")
	server, _, _ := key.GetStringValue("ProxyServer")
	bypass, _, _ := key.GetStringValue("ProxyOverride")
	pac, _, _ := key.GetStringValue("AutoConfigURL")
	if enabled == 0 || server == "" {
		if pac != "" {
			return Route{}, errors.New("检测到自动代理脚本，Rclone 无法直接使用 PAC，请设置自定义代理")
		}
		return Route{}, nil
	}
	return parseWindowsRoute(server, bypass), nil
}

func parseWindowsRoute(server, bypass string) Route {
	route := Route{}
	if !strings.Contains(server, "=") {
		route.httpURL = strings.TrimSpace(server)
		route.httpsURL = route.httpURL
	} else {
		var socks string
		for _, part := range strings.Split(server, ";") {
			scheme, host, found := strings.Cut(strings.TrimSpace(part), "=")
			if !found || host == "" {
				continue
			}
			switch strings.ToLower(scheme) {
			case "http":
				route.httpURL = host
			case "https":
				route.httpsURL = host
			case "socks":
				socks = "socks5://" + host
			}
		}
		if route.httpURL == "" {
			route.httpURL = socks
		}
		if route.httpsURL == "" {
			route.httpsURL = socks
		}
	}
	var hosts []string
	for _, host := range strings.Split(bypass, ";") {
		host = strings.TrimSpace(host)
		if host != "" && !strings.HasPrefix(host, "<") {
			hosts = append(hosts, host)
		}
	}
	route.bypass = strings.Join(hosts, ",")
	return route
}
