package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Real fsnotify events and a real Rclone process, all in temporary directories.
func TestDeleteHistorySurvivesReopen(t *testing.T) {
	s, root := testService(t)
	left, right := t.TempDir(), t.TempDir()
	addAlias(t, s, right)
	const key = "文献/报告.conflict-3d984e52.txt"
	const peer = "文献/报告.conflict-aaaa1111-2.txt"
	const regular = "文献/报告.txt"
	for _, dir := range []string{left, right} {
		if err := os.Mkdir(filepath.Join(dir, "文献"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{key, peer, regular} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.SaveTask(TaskRequest{Name: "Archives", LocalRoot: left, RemoteName: "qa-target", PollSeconds: 5, ConfirmDeletes: true}); err != nil {
		t.Fatal(err)
	}
	task := s.Status().Tasks[0]
	wait := func(ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(35 * time.Second)
		for !ready() {
			if time.Now().After(deadline) {
				v := s.Status()
				t.Fatalf("timeout: issues=%v queue=%+v history=%+v", v.Issues, v.Queue, v.History)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	wait(func() bool {
		bases, err := s.store.Baselines(t.Context(), task.ID)
		v := s.Status()
		return err == nil && len(bases) == 3 && !v.Checked[task.ID].IsZero() && len(v.Queue) == 0
	})
	if err := os.Remove(filepath.Join(left, key)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(right, peer)); err != nil {
		t.Fatal(err)
	}
	wait(func() bool { page, err := s.Activities("delete", "", 0); return err == nil && len(page.Items) == 2 })
	for _, dir := range []string{left, right} {
		for _, name := range []string{key, peer} {
			if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("file remains: %s: %v", name, err)
			}
		}
		if data, err := os.ReadFile(filepath.Join(dir, regular)); err != nil || string(data) != regular {
			t.Fatal("original was modified")
		}
	}
	// Recent actions must survive restarts without starting a sync worker.
	s.Close()
	reopened, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for action, want := range map[string]string{"deleteRemote": key, "deleteLocal": peer} {
		page, err := reopened.Activities(action, "报告.conflict-", 0)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("missing %s: %+v %v", action, page, err)
		}
		entry := page.Items[0]
		if entry.ID == 0 || entry.Task != "Archives" || entry.Path != want || entry.At.IsZero() {
			t.Fatalf("bad activity: %+v", entry)
		}
		found := false
		for _, item := range reopened.Status().History {
			if item.ID == entry.ID {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing from recent history: %+v", entry)
		}
	}
}
