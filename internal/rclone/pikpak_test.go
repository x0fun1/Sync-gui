package rclone

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rclone-gui/internal/syncer"
)

func pikPakFixture(t *testing.T, handler http.Handler) Options {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"user.mypikpak.com", "api-drive.mypikpak.com"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := filepath.Join(t.TempDir(), "fixture.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	serverConfig := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect || (req.Host != "user.mypikpak.com:443" && req.Host != "api-drive.mypikpak.com:443") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		local := tls.Server(conn, serverConfig)
		defer local.Close()
		request, err := http.ReadRequest(bufio.NewReader(local))
		if err != nil {
			t.Error(err)
			return
		}
		defer request.Body.Close()
		response := httptest.NewRecorder()
		response.Header().Set("Content-Type", "application/json")
		response.Header().Set("Connection", "close")
		handler.ServeHTTP(response, request)
		result := response.Result()
		defer result.Body.Close()
		if err := result.Write(local); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(fixture.Close)
	options := authOptions(t, fixture.URL)
	options.Environment = append(options.Environment, "RCLONE_CA_CERT="+roots)
	return options
}

func TestPikPakCreateAndReuseLogin(t *testing.T) {
	const login = "qa@example.invalid"
	const pass = " 仅测试 +&?#%/\u2603!  "
	var signedIn, listed atomic.Int32
	var uploaded atomic.Bool
	const expectedName = "示例：机遇、风险与挑战？｜报告.pdf"
	file := map[string]any{"id": "test-file", "kind": "drive#file", "name": expectedName, "phase": "PHASE_TYPE_COMPLETE", "size": "7", "links": map[string]any{}, "modified_time": "2025-01-01T00:00:00Z"}
	endpoints := http.NewServeMux()
	endpoints.HandleFunc("POST /v1/shield/captcha/init", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"captcha_token":"fixture-captcha","expires_in":300}`)
	})
	endpoints.HandleFunc("POST /v1/auth/signin", func(w http.ResponseWriter, r *http.Request) {
		var values struct{ Username, Password string }
		if json.NewDecoder(r.Body).Decode(&values) != nil || values.Username != login || values.Password != pass {
			t.Error("PikPak credentials changed in transit")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		signedIn.Add(1)
		_, _ = io.WriteString(w, `{"access_token":"fixture-access","token_type":"Bearer","refresh_token":"fixture-refresh","expires_in":3600}`)
	})
	endpoints.HandleFunc("GET /drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-access" {
			t.Error("saved token missing")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		listed.Add(1)
		if uploaded.Load() && !strings.Contains(r.URL.Query().Get("filters"), "drive#folder") {
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{file}})
			return
		}
		_, _ = io.WriteString(w, `{"files":[]}`)
	})
	endpoints.HandleFunc("POST /drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		var data struct {
			Name, Kind, Hash string
			Size             int64
		}
		if json.NewDecoder(r.Body).Decode(&data) != nil || data.Name != expectedName || data.Kind != "drive#file" || data.Hash == "" || data.Size != 7 || uploaded.Swap(true) {
			t.Errorf("unexpected PikPak upload name %q, kind %q, size %d", data.Name, data.Kind, data.Size)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Emulate PikPak accepting an existing payload by content hash.
		_ = json.NewEncoder(w).Encode(map[string]any{"file": file})
	})
	options := pikPakFixture(t, endpoints)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	wizard, err := NewWizard(ctx, options, "qa-pikpak", "pikpak", false)
	if err != nil {
		t.Fatal(err)
	}
	defer wizard.Close()
	var step AuthStep
	for _, answer := range []string{"", login, pass, "false"} {
		step, err = wizard.Next(ctx, answer)
		if err != nil || step.Issue != "" {
			t.Fatalf("PikPak step failed: %v %s", err, step.Issue)
		}
	}
	if !step.Done || signedIn.Load() != 1 {
		t.Fatal("expected one successful PikPak login")
	}
	if err := wizard.Commit(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(options.ConfigPath)
	if err != nil || bytes.Contains(data, []byte(pass)) || !bytes.Contains(data, []byte("fixture-access")) {
		t.Fatal("unexpected saved credentials")
	}
	client, err := Start(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.List(ctx, "qa-pikpak:", false, func(Entry) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if signedIn.Load() != 1 || listed.Load() == 0 {
		t.Fatal("existing connection did not reuse its token")
	}
	t.Run("upload_and_read_back_fullwidth_name", func(t *testing.T) {
		name, err := syncer.NativePath("示例:机遇、风险与挑战?|报告.pdf")
		if err != nil || runtime.GOOS == "windows" && name != expectedName {
			t.Fatalf("unexpected source %q: %v", name, err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("example"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := client.CopyNew(ctx, dir, name, "qa-pikpak:", name); err != nil {
			t.Fatal(err)
		}
		if !uploaded.Load() {
			t.Fatal("PikPak did not receive the upload")
		}
		info, err := client.Stat(ctx, "qa-pikpak:", name)
		if err != nil || info.Path != name || info.Size != 7 {
			t.Fatalf("unexpected PikPak stat: %+v %v", info, err)
		}
		var items []Entry
		err = client.List(ctx, "qa-pikpak:", true, func(e Entry) error { items = append(items, e); return nil })
		if err != nil || len(items) != 1 || items[0].Path != name || items[0].Name != name {
			t.Fatalf("unexpected PikPak list: %+v %v", items, err)
		}
	})
}
