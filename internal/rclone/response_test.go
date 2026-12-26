package rclone

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPikPakFailedInitializationCannotSignalDeletion(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"object not found"}`))
	}))
	defer server.Close()
	client := &Client{endpoint: server.URL, http: server.Client(), pikpak: pikPakSessions([]RemoteInfo{{Name: "shared", Type: "pikpak"}})}
	for _, root := range []string{"shared:first", "shared:second"} {
		_, err := client.Stat(t.Context(), root, "file")
		if err == nil || errors.Is(err, ErrRemoteNotFound) {
			t.Fatalf("backend failure signaled file absence: %v", err)
		}
	}
	if requests.Load() != 1 {
		t.Fatal("repeated initialization during failure cooldown")
	}
}

func TestSanitizedTokenFailures(t *testing.T) {
	for reason, want := range map[string]string{
		"oauth2: token: invalid_grant":              "拒绝刷新",
		"failed to retrieve captcha token: timeout": "网络",
		"token endpoint: 429 Too Many Requests":     "过于频繁",
		"token: captcha_invalid":                    "安全验证",
		"unauthenticated":                           "远端认证失败",
	} {
		response := httptest.NewRecorder()
		response.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(response).Encode(map[string]string{"error": reason + " private-value"})
		err := decodeRCError(response.Result())
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-value") || errors.Is(err, ErrRemoteNotFound) {
			t.Errorf("%q: %v", reason, err)
		}
	}
}

func TestPikPakRejectsSiblingListing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/operations/fsinfo" {
			_, _ = w.Write([]byte(`{"Name":"shared"}`))
			return
		}
		_, _ = w.Write([]byte(`{"list":[{"Path":"work-copy/file.txt","Size":1}]}`))
	}))
	defer server.Close()
	client := &Client{endpoint: server.URL, http: server.Client(), pikpak: pikPakSessions([]RemoteInfo{{Name: "shared", Type: "pikpak"}})}
	err := client.List(t.Context(), "shared:work", true, func(Entry) error {
		t.Fatal("sibling reached index")
		return nil
	})
	if err == nil || errors.Is(err, ErrRemoteNotFound) {
		t.Fatalf("unsafe listing: %v", err)
	}
}

func TestMalformedResponseCannotSignalDeletion(t *testing.T) {
	for _, payload := range []string{
		`{}`, `{"item":{}}`, `{"list":null}`, `{"list":[],"list":[]}`, `{"list":[]}{}`, `{"error":"config does not exist"}`,
		`{"list":[],"error":"partial result"}`, `{"list":[null]}`, `{"list":[{"Path":"one.txt"}]}`,
		`{"item":null}{}`, `{"item":null,"error":"not authorized"}`, `{"item":null,"item":null}`,
		`{"item":{"Path":"other.txt","Size":5}}`, `{"item":{"Path":"one.txt","Size":5,"ModTime":"invalid"}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if payload == `{"error":"config does not exist"}` {
				writer.WriteHeader(500)
			}
			_, _ = writer.Write([]byte(payload))
		}))
		client := &Client{endpoint: server.URL, http: server.Client()}
		if err := client.List(context.Background(), "test:", true, func(Entry) error { return nil }); err == nil {
			t.Errorf("accepted invalid listing %q", payload)
		}
		if _, err := client.Stat(context.Background(), "test:", "one.txt"); err == nil || errors.Is(err, ErrRemoteNotFound) {
			t.Errorf("invalid stat signaled missing file: %q", payload)
		}
		server.Close()
	}
}
