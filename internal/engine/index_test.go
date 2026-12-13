package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

type listingSource struct {
	Remote
	files   []rclone.Entry
	failure error
}

func (source *listingSource) List(ctx context.Context, root string, recursive bool, visit func(rclone.Entry) error) error {
	for _, entry := range source.files {
		if err := visit(entry); err != nil {
			return err
		}
	}
	return source.failure
}

func TestIncrementalRemoteIndex(t *testing.T) {
	ctx := context.Background()
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	task, err := model.NewTask("Index", t.TempDir(), "test:")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	remote := &listingSource{}
	for number := 0; number < snapshotBatchSize+1; number++ {
		remote.files = append(remote.files, rclone.Entry{Path: fmt.Sprintf("test-%03d", number), Size: int64(number), ModTime: time.Unix(100, 0)})
	}
	last := remote.files[snapshotBatchSize]
	baseline := syncer.Baseline{Local: syncer.Snapshot{Exists: true, Version: "local:256:100000000000"}, Remote: syncer.RemoteSnapshot(last.Size, last.ModTime.UnixNano(), "", nil)}
	if err := store.SaveBaseline(ctx, task.ID, last.Path, baseline); err != nil {
		t.Fatal(err)
	}
	engine := Engine{Store: store, Remote: remote}
	var index remoteIndex
	run := func() {
		t.Helper()
		if err := engine.reconcileRemote(ctx, task, &index); err != nil {
			t.Fatal(err)
		}
	}
	run()
	initial := index.batches
	if len(initial) != 2 {
		t.Fatal("expected two batches")
	}
	run()
	if index.batches[0] != initial[0] || index.batches[1] != initial[1] {
		t.Fatal("idle scan rewrote the index")
	}
	remote.files[0].Size++
	run()
	if index.batches[0] == initial[0] || index.batches[1] != initial[1] {
		t.Fatal("only the changed batch should be written")
	}
	if epoch, err := store.NextRemoteEpoch(ctx, task.ID); err != nil || epoch != 4 {
		t.Fatalf("unexpected writes: epoch %d, error %v", epoch, err)
	}
	remote.files = remote.files[:snapshotBatchSize]
	remote.failure = errors.New("listing interrupted")
	if err := engine.reconcileRemote(ctx, task, &index); err == nil {
		t.Fatal("accepted partial listing")
	}
	if index.complete {
		t.Fatal("failed scan must invalidate reusable epochs")
	}
	checkDeleted := func(expected bool) {
		t.Helper()
		queue, err := store.Pending(ctx, task.ID, snapshotBatchSize+1, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range queue {
			if entry.Path == last.Path && entry.Kind == syncer.ChangeDelete {
				found = true
			}
		}
		if found != expected {
			t.Fatalf("delete enqueued=%v, expected %v", found, expected)
		}
	}
	checkDeleted(false)
	remote.failure = nil
	run()
	checkDeleted(true)
	if err := store.Ack(ctx, task.ID, last.Path); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBaseline(ctx, task.ID, "late.txt", baseline); err != nil {
		t.Fatal(err)
	}
	run()
	queue, err := store.Queue(ctx, task.ID, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range queue {
		if entry.Path == "late.txt" && entry.Kind == syncer.ChangeDelete {
			return
		}
	}
	t.Fatal("baseline changes must invalidate idle scan shortcut")
}
