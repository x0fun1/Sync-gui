package config

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strings"
	"time"
)

func init() {
	platformRoute = macRoute
}

func macRoute() (Route, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return Route{}, errors.New("无法读取 macOS 系统代理设置")
	}
	return parseMacRoute(string(output))
}

func parseMacRoute(output string) (Route, error) {
	values := make(map[string]string)
	var exceptions []string
	inExceptions := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "}" {
			inExceptions = false
			continue
		}
		key, value, ok := strings.Cut(line, " : ")
		if !ok {
			continue
		}
		if key == "ExceptionsList" {
			inExceptions = true
			continue
		}
		if inExceptions {
			exceptions = append(exceptions, value)
			continue
		}
		values[key] = value
	}
	proxy := func(prefix string) string {
		if values[prefix+"Enable"] != "1" || values[prefix+"Proxy"] == "" {
			return ""
		}
		return net.JoinHostPort(values[prefix+"Proxy"], values[prefix+"Port"])
	}
	route := Route{httpURL: proxy("HTTP"), httpsURL: proxy("HTTPS"), bypass: strings.Join(exceptions, ",")}
	if socks := proxy("SOCKS"); socks != "" {
		if route.httpURL == "" {
			route.httpURL = "socks5://" + socks
		}
		if route.httpsURL == "" {
			route.httpsURL = "socks5://" + socks
		}
	}
	if !route.Enabled() && (values["ProxyAutoConfigEnable"] == "1" || values["ProxyAutoDiscoveryEnable"] == "1") {
		return Route{}, errors.New("检测到自动代理脚本，请设置自定义代理地址")
	}
	return route, nil
}
