package rclone

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMalformedResponseCannotSignalDeletion(t *testing.T) {
	for _, payload := range []string{`{}`, `{"item":{}}`, `{"list":null}`, `{"list":[],"list":[]}`, `{"list":[]}{}`, `{"error":"config does not exist"}`} {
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
