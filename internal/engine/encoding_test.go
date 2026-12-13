package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rclone-gui/internal/syncer"
)

// Start with a persisted upload like the one left behind by v1.0.0. No task reset,
// name change or manual refresh should be needed for the next scan to converge.
func TestSpecialNamesResumeAndRoundTrip(t *testing.T) {
	eng, task := integrationPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	const name = "资料：甲/报告？/示例：文件、说明｜一.txt"
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	local := writeVersion(t, task.LocalRoot, name, "local seed", old)
	remote := filepath.Join(task.RemoteRoot, filepath.FromSlash(name))
	if err := eng.Store.Enqueue(ctx, task.ID, syncer.Change{Path: name, Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.Retry(ctx, task.ID, name, errors.New("上传文件失败，remote object not found"), 0); err != nil {
		t.Fatal(err)
	}
	var index remoteIndex
	cycle := func() {
		t.Helper()
		if err := eng.reconcileRemote(ctx, task, &index); err != nil {
			t.Fatal(err)
		}
		if err := eng.reconcileLocal(ctx, task); err != nil {
			t.Fatal(err)
		}
		eng.processTaskQueue(ctx, task, make(chan struct{}, 1))
		pending, err := eng.Store.Queue(ctx, task.ID, 10)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending = %+v, err=%v", pending, err)
		}
	}
	confirm := func(want string) {
		t.Helper()
		cycle()
		cycle()
		for _, root := range []string{task.LocalRoot, task.RemoteRoot} {
			var files []string
			if err := filepath.WalkDir(root, func(p string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !entry.IsDir() {
					rel, err := filepath.Rel(root, p)
					if err != nil {
						return err
					}
					files = append(files, filepath.ToSlash(rel))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if want == "" {
				if len(files) != 0 {
					t.Fatalf("left behind %q", files)
				}
			} else if len(files) != 1 || files[0] != name || !fileContains(filepath.Join(root, name), want) {
				t.Fatalf("files=%q, want %q with %q", files, name, want)
			}
		}
		bases, err := eng.Store.Baselines(ctx, task.ID)
		if err != nil || (want == "" && len(bases) != 0) || (want != "" && (len(bases) != 1 || bases[0].Path != name || bases[0].Baseline.Diverged())) {
			t.Fatalf("unexpected baseline %v %v", bases, err)
		}
	}
	confirm("local seed")
	writeVersion(t, task.RemoteRoot, name, "cloud update", old.Add(-time.Minute))
	confirm("cloud update")
	writeVersion(t, task.LocalRoot, name, "local update", old.Add(time.Minute))
	confirm("local update")
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	confirm("")
	writeVersion(t, task.RemoteRoot, name, "new cloud file", old)
	confirm("new cloud file")
	if err := os.Remove(remote); err != nil {
		t.Fatal(err)
	}
	confirm("")
}
