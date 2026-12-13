package rclone

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
