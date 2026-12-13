package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyLoginLaunchHidesWindow(t *testing.T) {
	if !Background([]string{"--autostart"}) {
		t.Fatal("login must start in tray")
	}
	for _, args := range [][]string{nil, {"--other"}, {"file.txt", "--autostart"}, {"--autostart=x"}} {
		if Background(args) {
			t.Fatalf("manual launch %v unexpectedly hidden", args)
		}
	}
}

func exerciseRegistration(t *testing.T, entry registration, exe string, check func()) {
	t.Helper()
	set := func(value *bool, enabled, moved bool) {
		t.Helper()
		state, err := configure(entry, exe, value)
		if err != nil || state.Enabled != enabled || state.OtherLocation != moved {
			t.Fatalf("registration=%+v, err=%v, want enabled=%t moved=%t", state, err, enabled, moved)
		}
	}
	on, off := true, false
	set(nil, false, false)
	set(&off, false, false)
	set(&on, true, false)
	set(nil, true, false)
	set(&on, true, false)
	check()
	exe = filepath.Join(t.TempDir(), "portable", filepath.Base(exe))
	set(nil, true, true)
	set(&off, false, false)
	set(&off, false, false)
	set(&on, true, false)
	set(&off, false, false)
}

func TestLaunchAgentLifecycle(t *testing.T) {
	file := agentFile(filepath.Join(t.TempDir(), "LaunchAgents", label+".plist"))
	exe := filepath.Join(t.TempDir(), "应用 & QA's", "RcloneSync")
	exerciseRegistration(t, file, exe, func() {
		info, err := os.Lstat(string(file))
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("missing agent: %v", err)
		}
		data, err := os.ReadFile(string(file))
		if err != nil || string(data) != string(agentData(exe)) {
			t.Fatalf("unexpected agent data: %s, %v", data, err)
		}
	})
	if _, err := os.Stat(string(file)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("agent not removed")
	}
	other := []byte("<plist><dict/></plist>")
	if err := os.WriteFile(string(file), other, 0600); err != nil {
		t.Fatal(err)
	}
	for _, v := range []bool{true, false} {
		if _, err := configure(file, exe, &v); !errors.Is(err, errUnrecognized) {
			t.Fatalf("foreign file accepted: %v", err)
		}
	}
	data, err := os.ReadFile(string(file))
	if err != nil || string(data) != string(other) {
		t.Fatal("foreign file changed")
	}
}

type brokenEntry struct{ failure error }

func (b brokenEntry) target() (string, error) { return "", nil }
func (b brokenEntry) install(string) error    { return b.failure }
func (b brokenEntry) remove() error           { return b.failure }

func TestRegistrationIsVerified(t *testing.T) {
	on := true
	for _, failure := range []error{os.ErrPermission, nil} {
		value, err := configure(brokenEntry{failure}, filepath.Join(t.TempDir(), "RcloneSync"), &on)
		if err == nil || value.Enabled {
			t.Fatal("registration was reported as enabled after a failed or ignored write")
		}
	}
}
