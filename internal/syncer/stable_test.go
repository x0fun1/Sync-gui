package syncer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaitForStableFile(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "upload.bin")
	if err := os.WriteFile(filePath, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}

	info, err := WaitForStableFile(context.Background(), filePath, 10*time.Millisecond, 2)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len("ready")) {
		t.Fatalf("stable file size = %d, want %d", info.Size(), len("ready"))
	}
}

func TestWaitForStableFileHonorsCancellation(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "upload.bin")
	if err := os.WriteFile(filePath, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := WaitForStableFile(ctx, filePath, time.Second, 2)
	if err != context.Canceled {
		t.Fatalf("WaitForStableFile() error = %v, want %v", err, context.Canceled)
	}
}
