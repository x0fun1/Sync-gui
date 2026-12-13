package syncer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProviderHashAgreement(t *testing.T) {
	location := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(location, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for algorithm, value := range map[string]string{
		"md5":     "900150983cd24fb0d6963f7d28e17f72",
		"SHA-1":   "a9993e364706816aba3e25717850c26c9cd0d89d",
		"SHA-256": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
	} {
		remote := RemoteSnapshot(3, 99, "id", map[string]string{algorithm: value})
		local, err := LocalSnapshotFor(context.Background(), location, true, remote.ContentID)
		if err != nil || !sameContent(local, remote) {
			t.Fatalf("mismatch for %s: %v", algorithm, err)
		}
		if !SameVersion(remote, RemoteSnapshot(3, 99, "id", nil)) {
			t.Fatalf("metadata poll differs for %s", algorithm)
		}
	}
}

func TestSafePathRejectsDirectoryLink(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "link")); err != nil {
		t.Skipf("links unavailable: %v", err)
	}
	for _, value := range []string{"link/file", "../external", "dir/../file", "/abs", "file\x00"} {
		if _, err := LocalPath(root, value); err == nil {
			t.Errorf("unsafe local path %q", value)
		}
	}
}
