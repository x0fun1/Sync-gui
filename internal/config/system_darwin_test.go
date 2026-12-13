package config

import "testing"

func TestMacProxyParsing(t *testing.T) {
	route, err := parseMacRoute("  ExceptionsList : <array> {\n    0 : *.example.org\n  }\n  HTTPEnable : 1\n  HTTPProxy : proxy\n  HTTPPort : 8080\n  SOCKSEnable : 1\n  SOCKSProxy : localhost\n  SOCKSPort : 1080\n")
	if err != nil || route.httpURL != "proxy:8080" || route.httpsURL != "socks5://localhost:1080" || route.bypass != "*.example.org" {
		t.Fatal("incorrect system proxy")
	}
	if _, err := parseMacRoute("ProxyAutoConfigEnable : 1\n"); err == nil {
		t.Fatal("ignored PAC script")
	}
}
