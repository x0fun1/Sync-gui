package watch

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rclone-gui/internal/syncer"
)

func TestLocalWatcherDetectsNestedWrite(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(root, "nested", "file.txt")
	if err := os.WriteFile(filePath, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	changes := make(chan syncer.Change, 8)
	localWatcher, err := NewLocal(root, changes)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- localWatcher.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	if err := os.WriteFile(filePath, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(time.Second)
	for {
		select {
		case change := <-changes:
			if change.Path == "nested/file.txt" {
				return
			}
		case <-deadline:
			t.Fatal("nested file change was not detected")
		}
	}
}

func TestLocalWatcherTracksDirectoriesCreatedAfterStartup(t *testing.T) {
	root := t.TempDir()
	changes := make(chan syncer.Change, 16)
	localWatcher, err := NewLocal(root, changes)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- localWatcher.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	directory := filepath.Join(root, "created", "level")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(directory, "file.txt")
	time.Sleep(100 * time.Millisecond)
	if err := os.WriteFile(filePath, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(time.Second)
	for {
		select {
		case change := <-changes:
			if change.Path == "created/level/file.txt" {
				return
			}
		case <-deadline:
			t.Fatal("new nested directory was not watched")
		}
	}
}
