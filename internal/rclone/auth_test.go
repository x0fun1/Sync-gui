package rclone

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rclone-gui/internal/config"
)

func authOptions(t *testing.T, proxy string) Options {
	t.Helper()
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("Rclone unavailable")
	}
	route, err := config.Resolve(config.ProxySetting{Mode: config.ProxyModeCustom, URL: proxy}, config.Login{})
	if err != nil {
		t.Fatal(err)
	}
	return Options{Binary: binary, ConfigPath: filepath.Join(t.TempDir(), "qa.conf"), Environment: append(route.Environment(), "RCLONE_LOW_LEVEL_RETRIES=1")}
}

func TestPikPakPasswordReachesLogin(t *testing.T) {
	var requested atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect && r.Host == "user.mypikpak.com:443" {
			requested.Store(true)
		}
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	options := authOptions(t, proxy.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	wizard, err := NewWizard(ctx, options, "qa-pikpak", "pikpak", false)
	if err != nil {
		t.Fatal(err)
	}
	defer wizard.Close()
	const login = "demo@example.invalid"
	const pass = "qa-ONLY!"
	step, err := wizard.Next(ctx, "")
	for _, field := range []struct{ key, value string }{{"user", login}, {"pass", pass}, {"config_fs_advanced", "false"}} {
		if err != nil || step.Question == nil || step.Question.Name != field.key || step.Issue != "" {
			t.Fatalf("expected %s, got %v / %v", field.key, step.Question, err)
		}
		step, err = wizard.Next(ctx, field.value)
		if field.key == "pass" {
			staged, readErr := os.ReadFile(wizard.staged)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if bytes.Contains(staged, []byte(pass)) {
				t.Error("raw password written to staged config")
			}
			if !bytes.Contains(staged, []byte(login)) {
				t.Error("username was incorrectly obscured")
			}
		}
	}
	if !requested.Load() {
		t.Fatalf("Rclone did not reach the local proxy for PikPak login: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "代理") || strings.Contains(err.Error(), pass) || strings.Contains(err.Error(), login) {
		t.Fatalf("unexpected login error: %v", err)
	}
	if _, err := os.Stat(options.ConfigPath); !os.IsNotExist(err) {
		t.Fatal("failed login changed live config")
	}
}

func TestSecretContinuationDefaultsAndFailures(t *testing.T) {
	const hidden = "fixture-hidden-default"
	const clear = "fixture-entered-value"
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/config/create":
			_, _ = io.WriteString(w, `{"State":"ask","Option":{"Name":"user","DefaultStr":"fixture-hidden-default","Sensitive":true}}`)
		case "/config/update":
			var request struct{ Opt struct{ Result string } }
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Opt.Result != hidden {
				t.Error("wrong sensitive default or unprocessed value sent")
			}
			attempts.Add(1)
			_, _ = io.WriteString(w, `{"State":"pass","Option":{"Name":"pass","IsPassword":true}}`)
		case "/core/obscure":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"could not encode fixture-entered-value","input":{"clear":"fixture-entered-value"}}`)
		default:
			t.Error("unexpected API call")
		}
	}))
	defer srv.Close()
	wizard := &Wizard{configEdit: &configEdit{client: &Client{endpoint: srv.URL, http: srv.Client()}}, name: "fixture", provider: "pikpak"}
	step, err := wizard.Next(t.Context(), "")
	if err != nil || step.Question == nil || !step.Question.HasDefault || step.Question.DefaultStr != "" {
		t.Fatal("sensitive default was lost or exposed")
	}
	if _, err := wizard.Next(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := wizard.Next(t.Context(), clear); err == nil || strings.Contains(err.Error(), clear) || attempts.Load() != 1 {
		t.Fatal("failure to obscure a secret should abort without plaintext fallback")
	}
}

func TestAuthDiagnosticsDoNotExposeServerInput(t *testing.T) {
	for _, tc := range []struct{ reason, expected string }{
		{"failed to decode password - did you obscure it?", "解析"},
		{"failed to retrieve token using username/password: captcha_invalid (4002)", "安全验证"},
		{"failed to retrieve token using username/password: invalid_password", "账号和密码"},
		{"failed to retrieve token using username/password: dial tcp: timeout", "网络"},
		{"failed to retrieve token using username/password: access_denied", "权限"},
		{"oauth2: invalid_grant", "重新授权"},
		{"unknown backend failure", "服务商配置"},
	} {
		message := authIssue(tc.reason + " (private-example@example.invalid) https://example.invalid/?code=private-code")
		if !strings.Contains(message, tc.expected) || strings.Contains(message, "private") || strings.Contains(message, "example.invalid") {
			t.Errorf("unexpected diagnostic for %s", tc.reason)
		}
	}
}

func TestDeleteEncryptedRemoteKeepsEncryption(t *testing.T) {
	options := authOptions(t, "http://127.0.0.1:1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := os.WriteFile(options.ConfigPath, []byte("[delete-fixture]\ntype = local\n\n[keep-fixture]\ntype = local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := options.command(ctx, "config", "encryption", "set", "--password-command", "go env GOOS")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	options.Environment = append(options.Environment, "RCLONE_CONFIG_PASS="+runtime.GOOS)
	for _, name := range []string{"delete-fixture", "keep-fixture"} {
		if err := options.DeleteRemote(ctx, RemoteInfo{Name: name, Type: "local", Source: "file"}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(options.ConfigPath)
		if err != nil || !bytes.Contains(data, []byte("RCLONE_ENCRYPT_V0:")) || bytes.Contains(data, []byte("[keep-fixture]")) {
			t.Fatal("config encryption lost after deleting a remote")
		}
	}
}
