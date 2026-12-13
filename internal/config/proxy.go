package config

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/http/httpproxy"
)

type Login struct {
	User   string `json:"user"`
	Secret string `json:"secret"`
	Clear  bool   `json:"clear"`
}

type Route struct {
	httpURL     string
	httpsURL    string
	bypass      string
	Description string
}

var platformRoute = func() (Route, error) { return Route{}, nil }

func Resolve(proxy ProxySetting, login Login) (Route, error) {
	if err := proxy.Validate(); err != nil {
		return Route{}, err
	}
	if proxy.Mode == ProxyModeCustom {
		address, _ := url.Parse(proxy.URL)
		if login.User != "" {
			if strings.ContainsAny(login.User, ":\r\n\x00") || strings.ContainsAny(login.Secret, "\r\n\x00") {
				return Route{}, errors.New("代理凭据含有无效字符")
			}
			address.User = url.UserPassword(login.User, login.Secret)
		} else if login.Secret != "" {
			return Route{}, errors.New("请填写代理用户名")
		}
		address.Path = ""
		return Route{
			httpURL: address.String(), httpsURL: address.String(),
			bypass:      strings.Join(proxy.BypassHosts, ","),
			Description: "应用代理 · " + strings.ToUpper(address.Scheme) + " " + address.Host,
		}, nil
	}

	route, err := platformRoute()
	if err != nil {
		return Route{}, err
	}
	if route.httpURL == "" && route.httpsURL == "" {
		env := httpproxy.FromEnvironment()
		route.httpURL = env.HTTPProxy
		route.httpsURL = env.HTTPSProxy
		route.bypass = env.NoProxy
		if route.httpURL == "" && route.httpsURL == "" {
			route.httpURL = os.Getenv("ALL_PROXY")
			route.httpsURL = route.httpURL
		}
	}
	if route.httpURL == "" && route.httpsURL == "" {
		route.Description = "跟随系统 · 未检测到代理，直接连接"
		return route, nil
	}
	for _, address := range []*string{&route.httpURL, &route.httpsURL} {
		if *address == "" {
			continue
		}
		if !strings.Contains(*address, "://") {
			*address = "http://" + *address
		}
		parsed, parseErr := url.Parse(*address)
		if parseErr != nil || parsed.Hostname() == "" {
			return Route{}, errors.New("系统代理地址无效，请配置应用代理")
		}
		switch parsed.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return Route{}, errors.New("系统代理协议无法识别，请配置应用代理")
		}
	}
	route.Description = "跟随系统 · 已检测到代理"
	if route.httpURL == "" || route.httpsURL == "" {
		route.Description += "，部分协议直连"
	}
	return route, nil
}

func (route Route) Transport() *http.Transport {
	proxies := &httpproxy.Config{HTTPProxy: route.httpURL, HTTPSProxy: route.httpsURL, NoProxy: route.bypass}
	resolve := proxies.ProxyFunc()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(request *http.Request) (*url.URL, error) { return resolve(request.URL) }
	transport.ResponseHeaderTimeout = 20 * time.Second
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return transport
}

func (route Route) Enabled() bool {
	return route.httpURL != "" || route.httpsURL != ""
}

func (route Route) Environment() []string {
	upstream := route.httpsURL
	if upstream == "" {
		upstream = route.httpURL
	}
	var socks, tunnel string
	if strings.HasPrefix(upstream, "socks5") {
		parsed, _ := url.Parse(upstream)
		socks = parsed.Host
		if parsed.User != nil {
			secret, _ := parsed.User.Password()
			socks = parsed.User.Username() + ":" + secret + "@" + socks
		}
	} else {
		tunnel = upstream
	}
	return []string{
		"HTTP_PROXY=" + route.httpURL, "HTTPS_PROXY=" + route.httpsURL, "NO_PROXY=" + route.bypass,
		"ALL_PROXY=" + upstream, "RCLONE_HTTP_PROXY=",
		"RCLONE_SFTP_SOCKS_PROXY=" + socks, "RCLONE_FTP_SOCKS_PROXY=" + socks,
		"RCLONE_SFTP_HTTP_PROXY=" + tunnel, "RCLONE_FTP_HTTP_PROXY=" + tunnel,
	}
}

func (route Route) Test(ctx context.Context) error {
	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	transport := route.Transport()
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "https://downloads.rclone.org/version.txt", nil)
	if err != nil {
		return err
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		return errors.New("无法连接 Rclone 下载站，请检查代理地址、凭据或网络")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("下载站未返回成功状态，请检查网络或代理")
	}
	return nil
}
