package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

// Recreate an old client's paired copies after a period in which the watcher
// ignored all .conflict names. The provider exposes no hash in Stat.
func TestPreviouslyIgnoredCopiesReconcileIndividually(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	backend := &withoutHash{Remote: eng.Remote}
	eng.Remote = backend
	eng.StableInterval = 0
	eng.Settings.TransfersPerTask = 1
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	const original = "文献/报告.txt"
	const changed = "文献/报告.conflict-00000000.txt"
	const unpaired = "文献/报告.conflict-ffffffff.txt"
	for i := range 44 {
		name := fmt.Sprintf("文献/报告.conflict-%08x.txt", i)
		local := writeVersion(t, task.LocalRoot, name, "AAAA", stamp)
		writeVersion(t, task.RemoteRoot, name, "AAAA", stamp)
		left, err := syncer.LocalSnapshot(ctx, local, true)
		if err != nil {
			t.Fatal(err)
		}
		right, err := eng.remoteSnapshot(ctx, task, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Store.SaveBaseline(ctx, task.ID, name, syncer.Baseline{Local: left, Remote: right}); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(local); err != nil {
			t.Fatal(err)
		}
	}
	// Same metadata but changed bytes must defeat the deletion.
	writeVersion(t, task.RemoteRoot, changed, "BBBB", stamp)
	writeVersion(t, task.RemoteRoot, unpaired, "new file", stamp)
	for _, root := range []string{task.LocalRoot, task.RemoteRoot} {
		writeVersion(t, root, original, "original", stamp)
	}
	var index remoteIndex
	for range 3 {
		if err := eng.reconcileLocal(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := eng.reconcileRemote(ctx, task, &index); err != nil {
			t.Fatal(err)
		}
		eng.processTaskQueue(ctx, task, make(chan struct{}, 1))
		if q, err := eng.Store.Queue(ctx, task.ID, 5); err != nil || len(q) != 0 {
			t.Fatalf("pending %v %v", q, err)
		}
	}
	for _, root := range []string{task.LocalRoot, task.RemoteRoot} {
		for file, content := range map[string]string{original: "original", changed: "BBBB", unpaired: "new file"} {
			if !fileContains(filepath.Join(root, file), content) {
				t.Fatalf("lost %q at %q", file, root)
			}
		}
		if entries, err := os.ReadDir(filepath.Join(root, "文献")); err != nil || len(entries) != 3 {
			t.Fatalf("leftover copies: %v %v", entries, err)
		}
	}
	page, err := eng.Store.Activities(ctx, "delete", "", 0, 50)
	if err != nil || len(page.Items) != 43 {
		t.Fatalf("got %d deletes: %v", len(page.Items), err)
	}
	seen := map[string]bool{}
	for _, item := range page.Items {
		if item.Task != task.Name || item.Action != "deleteRemote" || seen[item.Path] || item.At.IsZero() {
			t.Fatalf("bad record %+v", item)
		}
		seen[item.Path] = true
	}
	for i := 1; i < 44; i++ {
		if !seen[fmt.Sprintf("文献/报告.conflict-%08x.txt", i)] {
			t.Fatalf("missing deletion %d", i)
		}
	}
}

type delayedDelete struct {
	Remote
	sent bool
}

func (d *delayedDelete) DeleteFile(ctx context.Context, root, key string) error {
	err := d.Remote.DeleteFile(ctx, root, key)
	d.sent = err == nil
	return err
}
func (d *delayedDelete) Stat(ctx context.Context, root, key string) (rclone.Entry, error) {
	if d.sent {
		d.sent = false
		return rclone.Entry{}, context.DeadlineExceeded
	}
	return d.Remote.Stat(ctx, root, key)
}

func TestDeletionRecordedOnceAfterLateConfirmation(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	const key = "delayed.txt"
	pending := state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}
	file := writeVersion(t, task.LocalRoot, key, "test", time.Now().Add(-time.Hour))
	if err := eng.processEvent(ctx, task, pending); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	eng.Remote = &delayedDelete{Remote: eng.Remote}
	if err := eng.processEvent(ctx, task, pending); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected timeout, got %v", err)
	}
	page, err := eng.Store.Activities(ctx, "delete", "", 0, 10)
	if err != nil || len(page.Items) != 0 {
		t.Fatal("unconfirmed deletion logged as completed")
	}
	base, ok, err := eng.Store.LoadBaseline(ctx, task.ID, key)
	if err != nil || !ok || !base.RemoteDeletePending {
		t.Fatal("lost pending confirmation")
	}
	if err := eng.reconcileRemote(ctx, task, &remoteIndex{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := eng.processEvent(ctx, task, pending); err != nil {
			t.Fatal(err)
		}
	}
	page, err = eng.Store.Activities(ctx, "deleteRemote", "", 0, 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].Path != key {
		t.Fatalf("unexpected records %+v %v", page, err)
	}
}
