package state

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

func TestStorePersistsTasksAndBaselines(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "state.db")
	localRoot := t.TempDir()
	task, err := model.NewTask("Documents", localRoot, "test:documents")
	if err != nil {
		t.Fatal(err)
	}

	store, err := Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	baseline := syncer.Baseline{
		Local:  syncer.Snapshot{Exists: true, Version: "local-v1"},
		Remote: syncer.Snapshot{Exists: true, Version: "remote-v1"},
	}
	if err := store.SaveBaseline(context.Background(), task.ID, "docs/file.txt", baseline); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tasks, err := store.Tasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != task.ID {
		t.Fatalf("stored tasks = %#v, want task %q", tasks, task.ID)
	}
	got, found, err := store.LoadBaseline(context.Background(), task.ID, "docs/file.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !found || got != baseline {
		t.Fatalf("stored baseline = %#v, found %v, want %#v", got, found, baseline)
	}
}

func TestRemotePollingQueuesUpdatesAndDeletions(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	baseline := syncer.Baseline{Remote: syncer.Snapshot{Exists: true, Version: "v1"}}
	if err := store.SaveBaseline(ctx, task.ID, "file.txt", baseline); err != nil {
		t.Fatal(err)
	}

	epoch, err := store.NextRemoteEpoch(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRemoteEntries(ctx, task.ID, epoch, []RemoteEntry{{
		Path:     "file.txt",
		Snapshot: syncer.Snapshot{Exists: true, Version: "v2"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueRemoteChanges(ctx, task.ID, epoch); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Path != "file.txt" || pending[0].Kind != syncer.ChangeUpsert {
		t.Fatalf("pending update = %#v", pending)
	}
	if err := store.Ack(ctx, task.ID, "file.txt"); err != nil {
		t.Fatal(err)
	}

	baseline.Remote.Version = "v2"
	if err := store.SaveBaseline(ctx, task.ID, "file.txt", baseline); err != nil {
		t.Fatal(err)
	}
	epoch, err = store.NextRemoteEpoch(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.QueueRemoteChanges(ctx, task.ID, epoch); err != nil {
		t.Fatal(err)
	}
	pending, err = store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Kind != syncer.ChangeDelete {
		t.Fatalf("pending deletion = %#v", pending)
	}
}

func TestPendingRetryDelay(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: "file.txt", Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	if err := store.Retry(ctx, task.ID, "file.txt", context.DeadlineExceeded, time.Hour); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending before retry time = %#v", pending)
	}
}

func TestClaimedPendingEventsRecoverAfterReopen(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "state.db")
	localRoot := t.TempDir()
	task, err := model.NewTask("Recovery", localRoot, "test:root")
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: "file.txt", Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Hour)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimPending() = %#v, %v", claimed, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	pending, err := store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Path != "file.txt" {
		t.Fatalf("pending events after reopen = %#v", pending)
	}
}

func TestStaleWorkerCannotAcknowledgeNewerEvent(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: "file.txt", Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimPending() = %#v, %v", claimed, err)
	}
	if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: "file.txt", Kind: syncer.ChangeDelete}); err != nil {
		t.Fatal(err)
	}
	second, err := store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Minute)
	if err != nil || len(second) != 0 {
		t.Fatalf("a second worker took an active path: %#v, %v", second, err)
	}
	if err := store.Complete(ctx, task.ID, claimed[0]); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Kind != syncer.ChangeDelete {
		t.Fatalf("newer pending event = %#v", pending)
	}
}

func TestRepeatedEventInvalidatesActiveClaim(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	change := syncer.Change{Path: "file.txt", Kind: syncer.ChangeUpsert}
	if err := store.Enqueue(ctx, task.ID, change); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimPending() = %#v, %v", claimed, err)
	}
	if err := store.Enqueue(ctx, task.ID, change); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(ctx, task.ID, claimed[0]); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Revision == claimed[0].Revision {
		t.Fatalf("requeued event after repeated change = %#v", pending)
	}
}

func TestReleasedPendingEventCanBeClaimedAgain(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: "file.txt", Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Hour)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimPending() = %#v, %v", claimed, err)
	}
	if err := store.ReleasePending(context.Background(), task.ID, claimed[0]); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Minute)
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("ClaimPending() after release = %#v, %v", reclaimed, err)
	}
}

func TestLocalSnapshotEpochQueuesUpdatesAndDeletions(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	baseline := syncer.Baseline{Local: syncer.Snapshot{Exists: true, Version: "local-v1"}}
	if err := store.SaveBaseline(ctx, task.ID, "file.txt", baseline); err != nil {
		t.Fatal(err)
	}

	epoch, err := store.NextLocalEpoch(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordLocalEntries(ctx, task.ID, epoch, []RemoteEntry{{
		Path:     "file.txt",
		Snapshot: syncer.Snapshot{Exists: true, Version: "local-v2"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueLocalChanges(ctx, task.ID, epoch); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Kind != syncer.ChangeUpsert {
		t.Fatalf("pending local update = %#v", pending)
	}
	if err := store.Ack(ctx, task.ID, "file.txt"); err != nil {
		t.Fatal(err)
	}

	epoch, err = store.NextLocalEpoch(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.QueueLocalChanges(ctx, task.ID, epoch); err != nil {
		t.Fatal(err)
	}
	pending, err = store.Pending(ctx, task.ID, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Kind != syncer.ChangeDelete {
		t.Fatalf("pending local deletion = %#v", pending)
	}
}

func TestTaskResultPersistsSuccessAndError(t *testing.T) {
	store, task := openTestStore(t)
	ctx := context.Background()
	if err := store.RecordTaskError(ctx, task.ID, context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTaskSuccess(ctx, task.ID, time.Date(2026, 12, 13, 4, 5, 6, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	tasks, err := store.Tasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].LastError != "" || tasks[0].LastSuccessfulSyncAt.IsZero() {
		t.Fatalf("persisted task status = %#v", tasks)
	}
	if err := store.RecordTaskError(ctx, task.ID, context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	tasks, err = store.Tasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tasks[0].LastError != context.DeadlineExceeded.Error() {
		t.Fatalf("persisted task error = %q", tasks[0].LastError)
	}
}

func openTestStore(t *testing.T) (*Store, model.Task) {
	t.Helper()
	localRoot := t.TempDir()
	task, err := model.NewTask("Test", localRoot, "test:root")
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store, task
}

func TestLegacyTaskAdoption(t *testing.T) {
	for _, empty := range []bool{true, false} {
		t.Run(fmt.Sprintf("empty=%t", empty), func(t *testing.T) {
			store, task := openTestStore(t)
			ctx := t.Context()
			task.LocalDirectoryID = ""
			if err := store.SaveTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			if !empty {
				if err := os.WriteFile(filepath.Join(task.LocalRoot, "24ch.txt"), []byte("data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			base := syncer.Baseline{Local: syncer.Snapshot{Exists: true, Version: "local:4:5", ContentID: "md5:old"}, Remote: syncer.RemoteSnapshot(4, 6, "id", nil)}
			for _, key := range []string{"24ch.txt", "other.txt"} {
				if err := store.SaveBaseline(ctx, task.ID, key, base); err != nil {
					t.Fatal(err)
				}
			}
			hash := sha256.Sum256([]byte(base.Remote.Version))
			copyName := fmt.Sprintf("24ch.conflict-%x-3.txt", hash[:4])
			if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: copyName, Kind: syncer.ChangeUpsert}); err != nil {
				t.Fatal(err)
			}
			if err := task.BindDirectories(); err != nil {
				t.Fatal(err)
			}
			if err := store.AdoptDirectories(ctx, task); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := store.LoadBaseline(ctx, task.ID, "24ch.txt"); err != nil || ok {
				t.Fatal("conflict was left marked synchronized")
			}
			if _, ok, err := store.LoadBaseline(ctx, task.ID, "other.txt"); err != nil || ok == empty {
				t.Fatal("unrelated records were mishandled")
			}
			if err := store.SaveBaseline(ctx, task.ID, "24ch.txt", base); err != nil {
				t.Fatal(err)
			}
			if err := store.AdoptDirectories(ctx, task); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := store.LoadBaseline(ctx, task.ID, "24ch.txt"); err != nil || !ok {
				t.Fatal("upgrade ran twice")
			}
		})
	}
}

func TestRemoveAdjacentStaleEntriesAndSubtree(t *testing.T) {
	store, task := openTestStore(t)
	ctx := t.Context()
	var entries []RemoteEntry
	for i := 0; i < 32; i++ {
		record := RemoteEntry{Path: fmt.Sprintf("docs/%02d.txt", i), Snapshot: syncer.RemoteSnapshot(4, 5, "", nil)}
		entries = append(entries, record)
	}
	if err := store.RecordRemoteEntries(ctx, task.ID, 1, entries); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueRemoteChanges(ctx, task.ID, 2); err != nil {
		t.Fatal(err)
	}
	for _, record := range entries {
		if ok, err := store.RemoteListed(ctx, task.ID, record.Path); err != nil || ok {
			t.Fatalf("stale key %s", record.Path)
		}
	}
	for _, key := range []string{"docs/a", "docs/b/c", "docs2/a", "other/docs/a"} {
		if err := store.SaveBaseline(ctx, task.ID, key, syncer.Baseline{Local: entries[0].Snapshot, Remote: entries[0].Snapshot}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.EnqueueSubtreeDelete(ctx, task.ID, "docs"); err != nil {
		t.Fatal(err)
	}
	queue, err := store.Queue(ctx, task.ID, 10)
	if err != nil || len(queue) != 2 || queue[0].Path != "docs/a" || queue[1].Path != "docs/b/c" {
		t.Fatalf("unexpected subtree %v", queue)
	}
}
