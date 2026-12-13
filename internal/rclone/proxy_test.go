package rclone

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/webdav"
	"rclone-gui/internal/config"
)

func TestRcloneWebDAVThroughHTTPProxy(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("Rclone unavailable")
	}
	var mu sync.Mutex
	seen := map[string]int{}
	dav := &webdav.Handler{FileSystem: webdav.NewMemFS(), LockSystem: webdav.NewMemLS()}
	proxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Host != "sync-proxy-test.invalid" || !request.URL.IsAbs() {
			t.Errorf("unexpected proxy target: %s", request.Host)
			writer.WriteHeader(403)
			return
		}
		mu.Lock()
		seen[request.Method]++
		mu.Unlock()
		dav.ServeHTTP(writer, request)
	}))
	defer proxy.Close()
	route, err := config.Resolve(config.ProxySetting{Mode: config.ProxyModeCustom, URL: proxy.URL}, config.Login{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	root := t.TempDir()
	t.Setenv("NO_PROXY", "*")
	t.Setenv("RCLONE_HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("RCLONE_CONFIG_WEBDAVQA_TYPE", "webdav")
	t.Setenv("RCLONE_CONFIG_WEBDAVQA_URL", "http://sync-proxy-test.invalid/")
	client, err := Start(ctx, Options{ConfigPath: filepath.Join(root, "qa.conf"), Environment: route.Environment()})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("transfer via proxy"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := client.CopyFile(ctx, root, "source.txt", "webdavqa:", "remote.txt"); err != nil {
		t.Fatal(err)
	}
	if err := client.List(ctx, "webdavqa:", true, func(entry Entry) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := client.CopyFile(ctx, "webdavqa:", "remote.txt", root, "download.txt"); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(root, "download.txt"))
	if err != nil || string(content) != "transfer via proxy" {
		t.Fatalf("download failed: %v", err)
	}
	if err := client.DeleteFile(ctx, "webdavqa:", "remote.txt"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, method := range []string{"PROPFIND", "PUT", "GET", "DELETE"} {
		if seen[method] == 0 {
			t.Fatalf("missing %s, proxy saw %v", method, seen)
		}
	}
}

func TestRcloneSOCKS5UnreachableDoesNotGoDirect(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("Rclone unavailable")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan bool, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		header := make([]byte, 2)
		_, err = io.ReadFull(conn, header)
		received <- err == nil && header[0] == 5
		_, _ = conn.Write([]byte{5, 255})
	}()
	route, err := config.Resolve(config.ProxySetting{Mode: config.ProxyModeCustom, URL: "socks5h://" + listener.Addr().String()}, config.Login{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG_SOCKSQA_TYPE", "webdav")
	t.Setenv("RCLONE_CONFIG_SOCKSQA_URL", "https://sync-proxy-test.invalid/")
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	client, err := Start(ctx, Options{ConfigPath: filepath.Join(t.TempDir(), "qa.conf"), Environment: append(route.Environment(), "RCLONE_LOW_LEVEL_RETRIES=1")})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.List(ctx, "socksqa:", true, func(Entry) error { return nil }); err == nil {
		t.Fatal("unavailable proxy unexpectedly succeeded")
	}
	select {
	case valid := <-received:
		if !valid {
			t.Fatal("expected a SOCKS5 connection")
		}
	case <-ctx.Done():
		t.Fatal("proxy was bypassed")
	}
}
