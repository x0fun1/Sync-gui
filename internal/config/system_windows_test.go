package config

import "testing"

func TestWindowsProxyParsing(t *testing.T) {
	route := parseWindowsRoute("http=proxy:8080;https=secure:8081", "<local>;*.example.org;localhost")
	if route.httpURL != "proxy:8080" || route.httpsURL != "secure:8081" || route.bypass != "*.example.org,localhost" {
		t.Fatal("incorrect system proxy")
	}
	route = parseWindowsRoute("socks=127.0.0.1:1080", "")
	if route.httpURL != "socks5://127.0.0.1:1080" || route.httpsURL != route.httpURL {
		t.Fatal("incorrect SOCKS proxy")
	}
}
