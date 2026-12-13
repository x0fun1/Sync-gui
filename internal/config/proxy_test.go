package config

import (
	"net/http"
	"strings"
	"testing"
)

func TestProxyRouting(t *testing.T) {
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		proxy := ProxySetting{Mode: ProxyModeCustom, URL: scheme + "://proxy.test:1234", BypassHosts: []string{"direct.test", "192.0.2.0/24"}}
		route, err := Resolve(proxy, Login{User: "proxy-user", Secret: "test-secret"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(route.Description, "proxy-user") || strings.Contains(route.Description, "test-secret") {
			t.Fatal("credentials in UI")
		}
		transport := route.Transport()
		for destination, proxied := range map[string]bool{"https://example.org": true, "http://example.org": true, "https://direct.test": false, "http://192.0.2.1": false, "http://127.0.0.1:9999": false} {
			req, err := http.NewRequest(http.MethodGet, destination, nil)
			if err != nil {
				t.Fatal(err)
			}
			selected, err := transport.Proxy(req)
			if err != nil || (selected != nil) != proxied || proxied && selected.Scheme != scheme {
				t.Errorf("unexpected route for %s over %s", destination, scheme)
			}
		}
	}
}
