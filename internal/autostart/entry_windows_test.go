package autostart

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestWindowsRegistration(t *testing.T) {
	// Never test against the real Run key.
	entry := windowsEntry{`Software\RcloneSyncTest-` + filepath.Base(filepath.Dir(t.TempDir()))}
	key, existing, err := registry.CreateKey(registry.CURRENT_USER, entry.key, registry.ALL_ACCESS)
	if err != nil || existing {
		t.Fatalf("test key unavailable: %v, existing=%v", err, existing)
	}
	defer func() {
		key.Close()
		if err := registry.DeleteKey(registry.CURRENT_USER, entry.key); err != nil {
			t.Error(err)
		}
	}()
	exe := `C:\应用 & 备份\Rclone Sync\RcloneSync.exe`
	exerciseRegistration(t, entry, exe, func() {
		value, kind, err := key.GetStringValue(valueName)
		if err != nil || kind != registry.SZ || value != `"C:\应用 & 备份\Rclone Sync\RcloneSync.exe" --autostart` {
			t.Fatalf("unsafe startup command %q (%v)", value, err)
		}
	})
	on, off := true, false
	if _, err := configure(entry, `C:\`+strings.Repeat("😀", 125)+`\RcloneSync.exe`, &on); err == nil {
		t.Fatal("overlong command accepted")
	}
	for _, v := range []string{`"C:\Apps\Other.exe" --autostart`, `C:\Apps\anything.exe`, `"C:\RcloneSync.exe" --autostart --extra`} {
		if err := key.SetStringValue(valueName, v); err != nil {
			t.Fatal(err)
		}
		for _, action := range []*bool{&on, &off} {
			if _, err := configure(entry, exe, action); !errors.Is(err, errUnrecognized) {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		got, _, _ := key.GetStringValue(valueName)
		if got != v {
			t.Fatal("another entry was changed")
		}
	}
}
