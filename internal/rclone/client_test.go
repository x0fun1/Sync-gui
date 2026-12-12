package rclone

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalBackendOperations(t *testing.T) {
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone executable is not installed")
	}

	sourceRoot := t.TempDir()
	remoteRoot := t.TempDir()
	downloadRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceRoot, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "nested", "source.txt"), []byte("source data"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := Start(ctx, Options{Binary: binary})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	}()

	var listed []Entry
	if err := client.List(ctx, sourceRoot, true, func(entry Entry) error {
		listed = append(listed, entry)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !hasEntry(listed, "nested/source.txt", false) {
		t.Fatalf("recursive listing did not include nested file: %#v", listed)
	}

	entry, err := client.Stat(ctx, sourceRoot, "nested/source.txt")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Size != int64(len("source data")) {
		t.Fatalf("stat size = %d, want %d", entry.Size, len("source data"))
	}
	_, missingErr := client.Stat(ctx, sourceRoot, "missing.txt")
	if !errors.Is(missingErr, ErrRemoteNotFound) {
		t.Fatalf("missing stat error = %v, want ErrRemoteNotFound", missingErr)
	}

	if err := client.Mkdir(ctx, remoteRoot, "destination/nested"); err != nil {
		t.Fatal(err)
	}
	if err := client.CopyFile(ctx, sourceRoot, "nested/source.txt", remoteRoot, "destination/nested/uploaded.txt"); err != nil {
		t.Fatal(err)
	}
	if err := client.CopyFile(ctx, remoteRoot, "destination/nested/uploaded.txt", downloadRoot, "downloaded.txt"); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(downloadRoot, "downloaded.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "source data" {
		t.Fatalf("downloaded data = %q", contents)
	}

	if err := client.DeleteFile(ctx, remoteRoot, "destination/nested/uploaded.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(remoteRoot, "destination", "nested", "uploaded.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted file stat error = %v, want not-exist", err)
	}
}

func hasEntry(entries []Entry, relativePath string, isDir bool) bool {
	for _, entry := range entries {
		if strings.ReplaceAll(entry.Path, "\\", "/") == relativePath && entry.IsDir == isDir {
			return true
		}
	}
	return false
}
