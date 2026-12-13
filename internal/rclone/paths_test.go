package rclone

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rclone-gui/internal/syncer"
)

func TestEncodedPathsOnMemoryRemote(t *testing.T) {
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone is not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, err := Start(ctx, Options{Binary: binary, ConfigPath: filepath.Join(t.TempDir(), "test.conf")})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	dir := filepath.Join(t.TempDir(), "本地：资料？")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	fs, err := client.FSInfo(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	native, err := NativeRoot(fs.Root)
	if err != nil || !fs.Features.IsLocal || !strings.EqualFold(native, dir) {
		t.Fatalf("root %q -> %q -> %q: %v", dir, fs.Root, native, err)
	}
	const remote = ":memory:bucket"
	standard := []string{"dir:one/Report:1.txt", "dir:one/Report：1.txt", "dir:one/中文?|*<>\".txt", "dir:one/‛‛.txt", `dir:one/literal\name.txt`}
	expected := map[string]string{}
	for i, wire := range standard {
		name, err := syncer.NativePath(wire)
		if err != nil {
			t.Fatalf("%q: %v", wire, err)
		}
		if _, duplicate := expected[name]; duplicate {
			t.Fatalf("two keys map to %q", name)
		}
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		content := fmt.Sprintf("item %d", i)
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := client.CopyNew(ctx, dir, name, remote, name); err != nil {
			t.Fatalf("upload %q: %v", name, err)
		}
		digest, err := client.HashFile(ctx, remote, name, "md5:")
		if err != nil || digest != fmt.Sprintf("md5:%x", md5.Sum([]byte(content))) {
			t.Fatalf("hash %q: %s %v", name, digest, err)
		}
		expected[name] = content
	}
	check := func() {
		t.Helper()
		seen := map[string]bool{}
		if err := client.List(ctx, remote, true, func(item Entry) error {
			if item.IsDir {
				return nil
			}
			if _, ok := expected[item.Path]; !ok || seen[item.Path] {
				return fmt.Errorf("unexpected file %q", item.Path)
			}
			seen[item.Path] = true
			return nil
		}); err != nil || len(seen) != len(expected) {
			t.Fatalf("list %v, want %v: %v", seen, expected, err)
		}
	}
	check()
	for name, content := range expected {
		dst := t.TempDir()
		if err := client.CopyNew(ctx, remote, name, dst, name); err != nil {
			t.Fatalf("download %q: %v", name, err)
		}
		data, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil || string(data) != content {
			t.Fatalf("downloaded %q: %s %v", name, data, err)
		}
		if err := client.DeleteFile(ctx, remote, name); err != nil {
			t.Fatal(err)
		}
		delete(expected, name)
		check()
	}
	err = client.CopyFile(ctx, dir, "absent.txt", remote, "missing.txt")
	if err == nil || !strings.Contains(err.Error(), "本地源文件") || !strings.Contains(err.Error(), "absent.txt") {
		t.Fatalf("bad upload error: %v", err)
	}
	err = client.CopyFile(ctx, remote, "absent.txt", dir, "missing.txt")
	if err == nil || !strings.Contains(err.Error(), "云端源文件") || !strings.Contains(err.Error(), "absent.txt") {
		t.Fatalf("bad download error: %v", err)
	}
	if _, err := client.Stat(ctx, remote, "../escape"); !errors.Is(err, syncer.ErrPathEncoding) {
		t.Fatalf("unsafe path not rejected: %v", err)
	}
}
