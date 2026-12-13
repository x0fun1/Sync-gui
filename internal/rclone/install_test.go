package rclone

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallOnlyVerifiedExecutable(t *testing.T) {
	root := t.TempDir()
	const name = "release/rclone"
	var content bytes.Buffer
	writer := zip.NewWriter(&content)
	for _, file := range []string{"../../extra", name} {
		member, err := writer.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := member.Write([]byte("verified executable")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content.Bytes())
	dest := filepath.Join(root, "rclone")
	if err := os.WriteFile(dest, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		entry, digest string
		ok            bool
	}{
		{name, "incorrect", false},
		{"missing", hex.EncodeToString(sum[:]), false},
		{name, hex.EncodeToString(sum[:]), true},
	} {
		err := installArchive(bytes.NewReader(content.Bytes()), int64(content.Len()), test.entry, test.digest, dest, nil)
		if (err == nil) != test.ok {
			t.Fatalf("unexpected install result: %v", err)
		}
		want := "original"
		if test.ok {
			want = "verified executable"
		}
		data, err := os.ReadFile(dest)
		if err != nil || string(data) != want {
			t.Fatal("unexpected installation content")
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 1 {
			t.Fatal("extra archive files or temporary files left behind")
		}
	}
}
