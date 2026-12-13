package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

func TestFirstRunMergesFilesIgnoringNewerEmptyFolder(t *testing.T) {
	for _, sourceIsRemote := range []bool{true, false} {
		t.Run(fmt.Sprintf("cloudSource=%t", sourceIsRemote), func(t *testing.T) {
			eng, task := integrationPair(t)
			source, target := task.LocalRoot, task.RemoteRoot
			want := syncer.ActionUpload
			if sourceIsRemote {
				source, target = target, source
				want = syncer.ActionDownload
			}
			old := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Second)
			for i := 0; i < 100; i++ {
				writeVersion(t, source, fmt.Sprintf("reports/%03d.txt", i), fmt.Sprintf("only copy %d", i), old.Add(time.Duration(i)*time.Minute))
			}
			if err := os.Mkdir(filepath.Join(target, "reports"), 0700); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{source, filepath.Join(source, "reports")} {
				if err := os.Chtimes(dir, old, old); err != nil {
					t.Fatal(err)
				}
			}
			var attempts, wrong atomic.Int32
			eng.OnTransfer = func(_ model.Task, _ string, action syncer.Action, done bool, err error) {
				if done {
					return
				}
				if action != want {
					wrong.Add(1)
				} else {
					attempts.Add(1)
				}
			}
			eng.PollInterval = 250 * time.Millisecond
			r := startEngine(t, eng)
			defer r.stop(t)
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			waitFor(t, ctx, func() bool {
				if wrong.Load() > 0 {
					t.Fatal("a new task attempted to delete or overwrite the only source")
				}
				bases, err := eng.Store.Baselines(ctx, task.ID)
				return err == nil && len(bases) == 100
			}, r.lastError)
			for _, root := range []string{source, target} {
				for i := 0; i < 100; i++ {
					if !fileContains(filepath.Join(root, fmt.Sprintf("reports/%03d.txt", i)), fmt.Sprintf("only copy %d", i)) {
						t.Fatalf("lost %d", i)
					}
				}
			}
			if wrong.Load() != 0 || attempts.Load() != 100 {
				t.Fatalf("copies=%d invalid operations=%d", attempts.Load(), wrong.Load())
			}
		})
	}
}

func TestReplacementRootCannotPropagateDeletion(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	key := "one.txt"
	writeVersion(t, task.LocalRoot, key, "unique", time.Now().Add(-time.Hour))
	pending := state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}
	if err := eng.processEvent(ctx, task, pending); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(task.LocalRoot, task.LocalRoot+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(task.LocalRoot, 0700); err != nil {
		t.Fatal(err)
	}
	pending.Kind = syncer.ChangeDelete
	if err := eng.processEvent(ctx, task, pending); err == nil {
		t.Fatal("missing root guard")
	}
	if !fileContains(filepath.Join(task.RemoteRoot, key), "unique") {
		t.Fatal("deleted cloud data")
	}
}

func TestNewFileDisappearsBeforeProcessing(t *testing.T) {
	eng, task := integrationPair(t)
	filepathKey := "ephemeral.txt"
	pending := state.PendingEvent{Path: filepathKey, Kind: syncer.ChangeDelete}
	if err := eng.processEvent(t.Context(), task, pending); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := eng.Store.LoadBaseline(t.Context(), task.ID, filepathKey); err != nil || ok {
		t.Fatal("tombstone created for an unpaired file")
	}
	writeVersion(t, task.RemoteRoot, filepathKey, "only cloud", time.Now().Add(-time.Hour))
	if err := eng.processEvent(t.Context(), task, pending); err != nil {
		t.Fatal(err)
	}
	if !fileContains(filepath.Join(task.LocalRoot, filepathKey), "only cloud") {
		t.Fatal("stale event deleted later remote creation")
	}
	if err := os.Remove(filepath.Join(task.RemoteRoot, filepathKey)); err != nil {
		t.Fatal(err)
	}
	if err := eng.processEvent(t.Context(), task, pending); !errors.Is(err, errAwaitingScan) {
		t.Fatal("delete allowed before first full remote scan")
	}
}

func TestDeleteVersusEditAndUnreliableCloud(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	const key = "protected.txt"
	when := time.Now().Add(-time.Hour).Truncate(time.Second)
	local := writeVersion(t, task.LocalRoot, key, "first", when)
	remote := filepath.Join(task.RemoteRoot, key)
	pending := state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}
	process := func() {
		t.Helper()
		if err := eng.processEvent(ctx, task, pending); err != nil {
			t.Fatal(err)
		}
	}
	var index remoteIndex
	scan := func() {
		t.Helper()
		if err := eng.reconcileRemote(ctx, task, &index); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(path string) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	process()
	scan()
	remove(local)
	writeVersion(t, task.RemoteRoot, key, "saved in cloud", when.Add(time.Minute))
	pending.Kind = syncer.ChangeDelete
	process()
	if !fileContains(local, "saved in cloud") {
		t.Fatal("remote change lost to local deletion")
	}
	scan()
	remove(remote)
	if err := eng.processEvent(ctx, task, pending); !errors.Is(err, errAwaitingScan) {
		t.Fatal("stat alone authorized deletion")
	}
	real := eng.Remote
	eng.Remote = &listingSource{Remote: real, failure: errors.New("interrupted listing")}
	if err := eng.reconcileRemote(ctx, task, &index); err == nil {
		t.Fatal("failed listing accepted")
	}
	if err := eng.processEvent(ctx, task, pending); !errors.Is(err, errAwaitingScan) || !fileContains(local, "saved in cloud") {
		t.Fatal("interrupted scan authorized deletion")
	}
	eng.Remote = real
	scan()
	writeVersion(t, task.LocalRoot, key, "saved locally", when.Add(2*time.Minute))
	process()
	if !fileContains(remote, "saved locally") {
		t.Fatal("local change lost to remote deletion")
	}
	scan()
	remove(local)
	eng.OnTransfer = func(_ model.Task, _ string, action syncer.Action, done bool, err error) {
		if action == syncer.ActionDeleteRemote && !done {
			writeVersion(t, task.LocalRoot, key, "quick save", when.Add(3*time.Minute))
		}
	}
	if err := eng.processEvent(ctx, task, pending); !errors.Is(err, ErrChangedDuringTransfer) || !fileContains(remote, "saved locally") {
		t.Fatal("temporary local absence propagated")
	}
	eng.OnTransfer = nil
	process()
	if !fileContains(remote, "quick save") {
		t.Fatal("late edit lost")
	}
	scan()
	remove(remote)
	scan()
	eng.OnTransfer = func(_ model.Task, _ string, action syncer.Action, done bool, err error) {
		if action == syncer.ActionDeleteLocal && !done {
			writeVersion(t, task.RemoteRoot, key, "cloud restored", when.Add(4*time.Minute))
		}
	}
	if err := eng.processEvent(ctx, task, pending); !errors.Is(err, ErrChangedDuringTransfer) || !fileContains(local, "quick save") {
		t.Fatal("cloud file recreated during deletion")
	}
	eng.OnTransfer = nil
	process()
	if !fileContains(local, "cloud restored") {
		t.Fatal("remote recreation ignored")
	}
}

type truncatedDownload struct{ Remote }

func (mock truncatedDownload) CopyFile(_ context.Context, _, _, root, key string) error {
	return os.WriteFile(filepath.Join(root, filepath.FromSlash(key)), []byte("short"), 0600)
}

func (mock truncatedDownload) Stat(ctx context.Context, root, key string) (rclone.Entry, error) {
	item, err := mock.Remote.Stat(ctx, root, key)
	item.Hashes = nil
	return item, err
}

func TestIncompleteDownloadWithoutCloudHash(t *testing.T) {
	eng, task := integrationPair(t)
	eng.Remote = truncatedDownload{Remote: eng.Remote}
	when := time.Now().Add(-time.Hour)
	const key = "safe.txt"
	left := writeVersion(t, task.LocalRoot, key, "keep me", when)
	writeVersion(t, task.RemoteRoot, key, "longer incoming file", when.Add(time.Minute))
	err := eng.processEvent(t.Context(), task, state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert})
	if !errors.Is(err, ErrChangedDuringTransfer) || !fileContains(left, "keep me") {
		t.Fatal("incomplete file replaced original")
	}
	if entries, _ := os.ReadDir(task.LocalRoot); len(entries) != 1 {
		t.Fatal("unremoved temporary file")
	}
}
