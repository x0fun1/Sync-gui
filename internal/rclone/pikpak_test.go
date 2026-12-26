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
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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

// A single-use refresh token exposes concurrent backend construction: only
// the first refresh may succeed, even if two tasks start at the same time.
func TestPikPakConcurrentFolders(t *testing.T) {
	var refreshes atomic.Int32
	endpoints := http.NewServeMux()
	endpoints.HandleFunc("POST /v1/auth/token", func(w http.ResponseWriter, r *http.Request) {
		if refreshes.Add(1) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"refresh token already used"}`)
			return
		}
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, `{"access_token":"fresh","token_type":"Bearer","refresh_token":"next","expires_in":3600}`)
	})
	endpoints.HandleFunc("POST /v1/shield/captcha/init", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"captcha_token":"fixture-captcha","expires_in":300}`)
	})
	endpoints.HandleFunc("GET /drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh" {
			t.Error("unexpected access token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch parent := r.URL.Query().Get("parent_id"); parent {
		case "":
			if strings.Contains(r.URL.Query().Get("filters"), "drive#file") {
				_, _ = io.WriteString(w, `{"files":[]}`)
				return
			}
			_, _ = io.WriteString(w, `{"files":[{"id":"a","kind":"drive#folder","name":"first"},{"id":"b","kind":"drive#folder","name":"second"}]}`)
		case "a", "b":
			file := map[string]any{
				"id": parent, "kind": "drive#file", "name": "same.txt", "size": "7",
				"links": map[string]any{}, "phase": "PHASE_TYPE_COMPLETE", "modified_time": "2025-01-01T00:00:00Z",
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{file}})
		default:
			t.Errorf("unexpected directory %q", parent)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	options := pikPakFixture(t, endpoints)
	const conf = `[qa-pikpak]
type = pikpak
device_id = 0123456789abcdef0123456789abcdef
token = {"access_token":"old","token_type":"Bearer","refresh_token":"once","expiry":"2020-01-01T00:00:00Z"}
`
	options.Remotes = []RemoteInfo{{Name: "qa-pikpak", Type: "pikpak"}}
	if err := os.WriteFile(options.ConfigPath, []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client, err := Start(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var group sync.WaitGroup
	start := make(chan struct{})
	for folder, id := range map[string]string{"first": "a", "second": "b"} {
		group.Go(func() {
			<-start
			fs := "qa-pikpak:" + folder
			var items []Entry
			err := client.List(ctx, fs, true, func(item Entry) error { items = append(items, item); return nil })
			if err != nil || len(items) != 1 || items[0].Path != "same.txt" || items[0].ID != id {
				t.Errorf("%s list: %+v, %v", folder, items, err)
				return
			}
			item, err := client.Stat(ctx, fs, "same.txt")
			if err != nil || item.Path != "same.txt" || item.ID != id {
				t.Errorf("%s stat: %+v, %v", folder, item, err)
			}
			if err := client.CheckDirectory(ctx, fs); err != nil {
				t.Errorf("%s check: %v", folder, err)
			}
		})
	}
	close(start)
	group.Wait()
	if got := refreshes.Load(); got != 1 {
		t.Errorf("refresh requests for one PikPak connection = %d, want 1", got)
	}
	data, err := client.call(ctx, "fscache/entries", map[string]any{})
	var cache struct{ Entries int }
	if err != nil || json.Unmarshal(data, &cache) != nil || cache.Entries != 1 {
		t.Errorf("expected one cached PikPak backend, got %s: %v", data, err)
	}
}

func TestPikPakFolderIsolation(t *testing.T) {
	// A real Rclone memory backend lets us exercise writes and deletes with
	// PikPak routing, without credentials or any network access.
	options := authOptions(t, "http://127.0.0.1:9")
	options.Remotes = []RemoteInfo{{Name: "shared", Type: "pikpak"}}
	if err := os.WriteFile(options.ConfigPath, []byte("[shared]\ntype = memory\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	client, err := Start(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	const left, right = "shared:/bucket/work/", "shared:bucket/work-copy"
	name, err := syncer.NativePath("sub/file:test?.txt")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, folder := range []string{left, right} {
		if err := client.Mkdir(ctx, folder, "sub"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "local"), []byte(folder), 0600); err != nil {
			t.Fatal(err)
		}
		if err := client.CopyNew(ctx, dir, "local", folder, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.DeleteFile(ctx, left, name); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stat(ctx, left, name); !errors.Is(err, ErrRemoteNotFound) {
		t.Fatalf("left after delete: %v", err)
	}
	if err := client.CopyFile(ctx, right, name, dir, "copy"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "copy")); err != nil || string(got) != right {
		t.Fatalf("wrong sibling content: %s, %v", got, err)
	}
	var files []string
	err = client.List(ctx, right, true, func(e Entry) error {
		if !e.IsDir {
			files = append(files, e.Path)
		}
		return nil
	})
	if err != nil || len(files) != 1 || files[0] != name {
		t.Fatalf("unexpected list %q: %v", files, err)
	}
	if _, err := client.Stat(ctx, "shared:bucket/../work", name); !errors.Is(err, syncer.ErrPathEncoding) {
		t.Fatalf("unsafe root: %v", err)
	}
	if err := client.DeleteFile(ctx, left, "../work-copy/other"); !errors.Is(err, syncer.ErrPathEncoding) {
		t.Fatalf("unsafe file: %v", err)
	}
}
