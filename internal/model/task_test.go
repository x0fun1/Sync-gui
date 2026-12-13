package model

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNewTask(t *testing.T) {
	localRoot := t.TempDir()
	task, err := NewTask("Work", localRoot, "remote:backup/work")
	if err != nil {
		t.Fatal(err)
	}
	if task.ID == "" || task.Name != "Work" || !task.Enabled {
		t.Fatalf("unexpected task: %#v", task)
	}
	if task.RemotePollSeconds != 15 {
		t.Fatalf("poll interval = %d, want 15", task.RemotePollSeconds)
	}
}

func TestTaskRejectsFileAsLocalRoot(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := NewTask("Work", filePath, "remote:backup")
	if err == nil {
		t.Fatal("NewTask accepted a file as a local root")
	}
}

func TestRootIdentityIgnoresTimesButRejectsReplacement(t *testing.T) {
	root := filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	task, err := NewTask("Time", root, "test:")
	if err != nil {
		t.Fatal(err)
	}
	if task.LocalDirectoryID == "" {
		t.Fatal("missing root identity")
	}
	for _, stamp := range []time.Time{time.Unix(1577836800, 0), time.Now().Add(time.Hour)} {
		if err := os.Chtimes(root, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := task.CheckDirectories(); err != nil {
			t.Fatalf("same directory after changing time: %v", err)
		}
	}
	if err := os.Rename(root, root+"-previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := task.CheckDirectories(); err == nil {
		t.Fatal("directory replacement not detected")
	}
}
