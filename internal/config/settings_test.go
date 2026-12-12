package config

import "testing"

func TestDefaultSettings(t *testing.T) {
	settings := DefaultSettings()
	if err := settings.Validate(); err != nil {
		t.Fatal(err)
	}
	if settings.MaximumConcurrentTransfers() != 4 {
		t.Fatalf("maximum concurrent transfers = %d, want 4", settings.MaximumConcurrentTransfers())
	}
}

func TestProxyValidation(t *testing.T) {
	credentialURL := "http://" + "user" + ":" + "pass" + "@proxy.local:8080"
	tests := []struct {
		name    string
		proxy   ProxySetting
		wantErr bool
	}{
		{name: "system mode", proxy: ProxySetting{Mode: ProxyModeSystem}},
		{name: "custom HTTP", proxy: ProxySetting{Mode: ProxyModeCustom, URL: "http://127.0.0.1:8080"}},
		{name: "custom SOCKS5", proxy: ProxySetting{Mode: ProxyModeCustom, URL: "socks5h://127.0.0.1:1080"}},
		{name: "unsupported scheme", proxy: ProxySetting{Mode: ProxyModeCustom, URL: "ftp://proxy.local:21"}, wantErr: true},
		{name: "credentials in URL", proxy: ProxySetting{Mode: ProxyModeCustom, URL: credentialURL}, wantErr: true},
		{name: "missing host", proxy: ProxySetting{Mode: ProxyModeCustom, URL: "http://:8080"}, wantErr: true},
		{name: "invalid port", proxy: ProxySetting{Mode: ProxyModeCustom, URL: "http://proxy.local:70000"}, wantErr: true},
		{name: "proxy path", proxy: ProxySetting{Mode: ProxyModeCustom, URL: "http://proxy.local:8080/path"}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.proxy.Validate()
			if (err != nil) != test.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestSettingsRejectUnboundedConcurrency(t *testing.T) {
	settings := DefaultSettings()
	settings.MaxParallelTasks = 33
	if err := settings.Validate(); err == nil {
		t.Fatal("Validate() accepted more than 32 parallel tasks")
	}
}
