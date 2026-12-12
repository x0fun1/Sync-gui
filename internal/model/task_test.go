package model

import (
	"os"
	"path/filepath"
	"testing"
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
