package autostart

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacLoginItemSyntaxAndRemoval(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	current, err := platformEntry()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "Rclone Sync & QA.app", "Contents", "MacOS", "RcloneSync")
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	if state, err := configure(current, target, &on); err != nil || !state.Enabled {
		t.Fatalf("failed to register: %v", err)
	}
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	if out, err := exec.Command("/usr/bin/plutil", "-lint", path).CombinedOutput(); err != nil {
		t.Fatalf("invalid plist: %s %v", out, err)
	}
	for key, want := range map[string]string{"Label": label, "ProgramArguments.0": target, "ProgramArguments.1": "--autostart", "RunAtLoad": "true", "LimitLoadToSessionType": "Aqua"} {
		data, err := exec.Command("/usr/bin/plutil", "-extract", key, "raw", path).Output()
		if err != nil || strings.TrimSpace(string(data)) != want {
			t.Fatalf("invalid %s %q: %v", key, data, err)
		}
	}
	if _, err := configure(current, target, &off); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("agent was not removed")
	}
}
