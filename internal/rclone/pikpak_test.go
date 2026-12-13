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
	"sync/atomic"
	"testing"
	"time"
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
		_, _ = io.WriteString(w, `{"files":[]}`)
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
}
