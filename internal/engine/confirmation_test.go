package engine

import (
	"context"
	"errors"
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

type countedRemote struct {
	Remote
	lists, stats, deletes atomic.Int32
}

// Reproduce a 1.0.2 job whose deletion has already been acknowledged, but
// whose stale list entry and queued observation survived a shutdown.
func TestLegacyDuplicateRetiresWithoutWaitingForPoll(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	const key = "duplicate.txt"
	remote := &countedRemote{Remote: eng.Remote}
	eng.Remote = remote
	if err := eng.Store.RecordRemoteEntries(ctx, task.ID, 1, []state.RemoteEntry{{Path: key, Snapshot: syncer.Snapshot{Exists: true, Version: "old"}}}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.QueueRemoteChanges(ctx, task.ID, 1); err != nil {
		t.Fatal(err)
	}
	eng.processTaskQueue(ctx, task, make(chan struct{}, 1))
	if q, err := eng.Store.Queue(ctx, task.ID, 5); err != nil || len(q) != 0 {
		t.Fatalf("stale work %+v %v", q, err)
	}
	if listed, err := eng.Store.RemoteListed(ctx, task.ID, key); err != nil || listed {
		t.Fatal("stale entry remained listed")
	}
	if log, err := eng.Store.Activities(ctx, "", "", 0, 5); err != nil || len(log.Items) != 0 {
		t.Fatal("duplicate activity")
	}
	if remote.lists.Load() != 0 || remote.stats.Load() != 1 || remote.deletes.Load() != 0 {
		t.Fatal("expected one stat only")
	}
}

type laggingBackend struct {
	Remote
	old   rclone.Entry
	stale bool
}

func (r *laggingBackend) DeleteFile(ctx context.Context, root, key string) error {
	err := r.Remote.DeleteFile(ctx, root, key)
	r.stale = err == nil
	return err
}

func (r *laggingBackend) Stat(ctx context.Context, root, key string) (rclone.Entry, error) {
	if r.stale {
		return r.old, nil
	}
	return r.Remote.Stat(ctx, root, key)
}

func TestAcceptedDeleteUsesOnlyPointChecksUntilConfirmed(t *testing.T) {
	eng, task := integrationPair(t)
	eng.StableInterval = 0
	ctx := t.Context()
	const key = "delayed.txt"
	local := writeVersion(t, task.LocalRoot, key, "original", time.Now().Add(-time.Hour))
	item := state.PendingEvent{Path: key, Kind: syncer.ChangeDelete}
	if err := eng.processEvent(ctx, task, item); err != nil {
		t.Fatal(err)
	}
	if err := eng.reconcileRemote(ctx, task, &remoteIndex{}); err != nil {
		t.Fatal(err)
	}
	old, err := eng.Remote.Stat(ctx, task.RemoteRoot, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	counter := &countedRemote{Remote: eng.Remote}
	backend := &laggingBackend{Remote: counter, old: old}
	eng.Remote = backend
	if err := eng.Store.Enqueue(ctx, task.ID, syncer.Change{Path: key, Kind: syncer.ChangeDelete}); err != nil {
		t.Fatal(err)
	}
	eng.processTaskQueue(ctx, task, make(chan struct{}, 1))
	q, err := eng.Store.Queue(ctx, task.ID, 1)
	if err != nil || len(q) != 1 || !q[0].Confirming || q[0].WaitScan != 0 || q[0].Attempts != 0 || q[0].RetryAt.IsZero() || q[0].LastError != "" {
		t.Fatalf("not in confirmation: %+v %v", q, err)
	}
	if listed, err := eng.Store.RemoteListed(ctx, task.ID, key); err != nil || !listed {
		t.Fatal("unconfirmed delete pruned index")
	}
	for range 3 {
		if err := eng.processEvent(ctx, task, item); !errors.Is(err, errAwaitingDelete) {
			t.Fatalf("expected confirmation, got %v", err)
		}
	}
	backend.stale = false
	claimed, err := eng.Store.ClaimPending(ctx, task.ID, 1, q[0].RetryAt.Add(time.Second), time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatal("no point check scheduled")
	}
	if err := eng.processEvent(ctx, task, claimed[0]); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.Complete(ctx, task.ID, claimed[0]); err != nil {
		t.Fatal(err)
	}
	if listed, err := eng.Store.RemoteListed(ctx, task.ID, key); err != nil || listed {
		t.Fatal("confirmed deletion not pruned")
	}
	if counter.deletes.Load() != 1 || counter.lists.Load() != 0 {
		t.Fatal("delete was repeated or caused a full list")
	}
	if page, err := eng.Store.Activities(ctx, "delete", "", 0, 5); err != nil || len(page.Items) != 1 {
		t.Fatal("expected one confirmed deletion")
	}
}

func (r *countedRemote) List(ctx context.Context, root string, recurse bool, visit func(rclone.Entry) error) error {
	r.lists.Add(1)
	return r.Remote.List(ctx, root, recurse, visit)
}
func (r *countedRemote) Stat(ctx context.Context, root, key string) (rclone.Entry, error) {
	r.stats.Add(1)
	return r.Remote.Stat(ctx, root, key)
}
func (r *countedRemote) DeleteFile(ctx context.Context, root, key string) error {
	r.deletes.Add(1)
	return r.Remote.DeleteFile(ctx, root, key)
}

func TestWatcherDeletePrunesOnlyOnePathWithoutRescan(t *testing.T) {
	eng, task := integrationPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	const key = "docs/报告.conflict-3d984e52.txt"
	const other = "docs/keep.txt"
	stamp := time.Now().Add(-time.Hour)
	for _, root := range []string{task.LocalRoot, task.RemoteRoot} {
		writeVersion(t, root, key, "pair", stamp)
		writeVersion(t, root, other, "keep", stamp)
	}
	counts := &countedRemote{Remote: eng.Remote}
	eng.Remote = counts
	eng.PollInterval = time.Hour
	var ready atomic.Int32
	eng.OnLocalReady = func(model.Task) { ready.Add(1) }
	run := startEngine(t, eng)
	defer run.stop(t)
	waitFor(t, ctx, func() bool {
		bases, err := eng.Store.Baselines(ctx, task.ID)
		pending, _ := eng.Store.Queue(ctx, task.ID, 1)
		return err == nil && len(bases) == 2 && len(pending) == 0 && ready.Load() == 1 && eng.Store.ScanNumber(task.ID) == 1
	}, run.lastError)
	previous, err := eng.Store.NextLocalEpoch(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(task.LocalRoot, key)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, func() bool {
		_, err := os.Stat(filepath.Join(task.RemoteRoot, key))
		pending, _ := eng.Store.Queue(ctx, task.ID, 1)
		records, _ := eng.Store.Activities(ctx, "delete", "", 0, 5)
		return os.IsNotExist(err) && len(pending) == 0 && len(records.Items) == 1
	}, run.lastError)
	if listed, err := eng.Store.RemoteListed(ctx, task.ID, key); err != nil || listed {
		t.Fatalf("deleted object still indexed: %v", err)
	}
	if listed, err := eng.Store.RemoteListed(ctx, task.ID, other); err != nil || !listed {
		t.Fatalf("unrelated row changed: %v", err)
	}
	if _, paired, err := eng.Store.LoadBaseline(ctx, task.ID, key); err != nil || paired {
		t.Fatalf("stale baseline: %v", err)
	}
	// Recreate and edit before the next scheduled poll. Neither should
	// require refreshing the whole directory or replay the old delete.
	for i, body := range []string{"recreated", "edited again"} {
		writeVersion(t, task.LocalRoot, key, body, stamp.Add(time.Duration(i+1)*time.Minute))
		waitFor(t, ctx, func() bool {
			pending, _ := eng.Store.Queue(ctx, task.ID, 1)
			return len(pending) == 0 && fileContains(filepath.Join(task.RemoteRoot, key), body)
		}, run.lastError)
	}
	if !fileContains(filepath.Join(task.RemoteRoot, other), "keep") {
		t.Fatal("unrelated file changed")
	}
	after, err := eng.Store.NextLocalEpoch(ctx, task.ID)
	if err != nil || after != previous+1 || ready.Load() != 1 || counts.lists.Load() != 1 || counts.deletes.Load() != 1 {
		t.Fatalf("local epochs %d -> %d, lists %d, deletes %d: %v", previous, after, counts.lists.Load(), counts.deletes.Load(), err)
	}
	t.Logf("delete, recreate, edit: extra local scans=%d, extra remote lists=%d, remote deletes=%d", after-previous-1, counts.lists.Load()-1, counts.deletes.Load())
}

type bufferedList struct {
	Remote
	file        rclone.Entry
	beforeFlush func()
}

func (r *bufferedList) List(_ context.Context, _ string, _ bool, visit func(rclone.Entry) error) error {
	if err := visit(r.file); err != nil {
		return err
	}
	if r.beforeFlush != nil {
		r.beforeFlush()
	}
	return nil
}

func TestOldListCannotResurrectDeletionOrHideIdenticalRecreation(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	const key = "same.txt"
	eng.StableInterval = 0
	when := time.Now().Add(-time.Hour).Truncate(time.Second)
	local := writeVersion(t, task.LocalRoot, key, "v1", when)
	if err := eng.processEvent(ctx, task, state.PendingEvent{Path: key}); err != nil {
		t.Fatal(err)
	}
	file, err := eng.Remote.Stat(ctx, task.RemoteRoot, key)
	if err != nil {
		t.Fatal(err)
	}
	counters := &countedRemote{Remote: eng.Remote}
	stale := &bufferedList{Remote: counters, file: file}
	eng.Remote = stale
	var index remoteIndex
	scan := func() {
		t.Helper()
		if err := eng.reconcileRemote(ctx, task, &index); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	for i := 0; i < 2; i++ {
		if err := os.Remove(local); err != nil {
			t.Fatal(err)
		}
		if err := eng.Store.Enqueue(ctx, task.ID, syncer.Change{Path: key, Kind: syncer.ChangeDelete}); err != nil {
			t.Fatal(err)
		}
		stale.beforeFlush = func() { eng.processTaskQueue(ctx, task, make(chan struct{}, 1)) }
		index = remoteIndex{} // force an in-flight batch to write its earlier observation
		scan()
		stale.beforeFlush = nil
		if i == 1 {
			scan()
			scan()
		} // eventual consistency over multiple polls
		if listed, err := eng.Store.RemoteListed(ctx, task.ID, key); err != nil || listed {
			t.Fatalf("stale entry reappeared %v", err)
		}
		if q, err := eng.Store.Queue(ctx, task.ID, 10); err != nil || len(q) > 0 {
			t.Fatalf("duplicate work %+v %v", q, err)
		}
		// Same name, contents and mtime, including a cached identical batch.
		writeVersion(t, task.RemoteRoot, key, "v1", when)
		scan()
		eng.processTaskQueue(ctx, task, make(chan struct{}, 1))
		if !fileContains(local, "v1") {
			t.Fatal("recreation was suppressed")
		}
	}
	if counters.deletes.Load() != 2 {
		t.Fatal("delete issued more than once per event")
	}
}

func TestScanWaitSleepsWithoutErrorsUntilSuccessfulListing(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	const key = "protected.txt"
	local := writeVersion(t, task.LocalRoot, key, "keep", time.Now().Add(-time.Hour))
	if err := eng.processEvent(ctx, task, state.PendingEvent{Path: key}); err != nil {
		t.Fatal(err)
	}
	var index remoteIndex
	if err := eng.reconcileRemote(ctx, task, &index); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(task.RemoteRoot, key)); err != nil {
		t.Fatal(err)
	}
	counts := &countedRemote{Remote: eng.Remote}
	eng.Remote = counts
	var reported atomic.Int32
	eng.OnError = func(model.Task, string, error) { reported.Add(1) }
	if err := eng.Store.Enqueue(ctx, task.ID, syncer.Change{Path: key, Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	work := func() { eng.processTaskQueue(ctx, task, make(chan struct{}, 1)) }
	for range 5 {
		work()
	}
	q, err := eng.Store.Queue(ctx, task.ID, 10)
	if err != nil || len(q) != 1 || !q[0].Confirming || q[0].Attempts != 0 || q[0].LastError != "" || q[0].WaitScan == 0 {
		t.Fatalf("unexpected status %+v %v", q, err)
	}
	if _, found, err := eng.Store.NextWork(ctx, task.ID); err != nil || found {
		t.Fatalf("timer scheduled while waiting %v", err)
	}
	eng.Remote = &listingSource{Remote: counts, failure: errors.New("offline")}
	if err := eng.reconcileRemote(ctx, task, &index); err == nil {
		t.Fatal("failed scan accepted")
	}
	work()
	if counts.stats.Load() != 1 || counts.lists.Load() != 0 || reported.Load() != 0 || !fileContains(local, "keep") {
		t.Fatal("busy retry, erroneous alert, rescan or premature delete")
	}
	eng.Remote = counts
	if err := eng.reconcileRemote(ctx, task, &index); err != nil {
		t.Fatal(err)
	}
	work()
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Fatal("verified deletion did not resume")
	}
	if q, err := eng.Store.Queue(ctx, task.ID, 1); err != nil || len(q) != 0 {
		t.Fatalf("queue did not drain %+v %v", q, err)
	}
}
