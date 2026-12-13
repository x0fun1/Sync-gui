package state

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

func TestUpgradeEncodingOnlyInvalidatesChangedPairsOnce(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "test.db")
	task, err := model.NewTask("upgrade", t.TempDir(), "qa:")
	if err != nil {
		t.Fatal(err)
	}
	open := func() *Store {
		t.Helper()
		s, err := Open(db)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	store := open()
	defer func() { store.Close() }()
	if err := store.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	baseline := syncer.Baseline{Local: syncer.Snapshot{Exists: true, Version: "A"}, Remote: syncer.Snapshot{Exists: true, Version: "A"}}
	keys := []string{"甲：乙.txt", "甲？丙.txt", "甲｜丁.txt", "normal.txt"}
	for _, name := range keys {
		if err := store.SaveBaseline(ctx, task.ID, name, baseline); err != nil {
			t.Fatal(err)
		}
		if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: name, Kind: syncer.ChangeUpsert}); err != nil {
			t.Fatal(err)
		}
		if err := store.Retry(ctx, task.ID, name, errors.New("pre-upgrade"), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(metadataBucket).Delete(encodingVersionKey) }); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = open()
	work, err := store.Queue(ctx, task.ID, 10)
	if err != nil || len(work) != len(keys) {
		t.Fatalf("queue lost: %v %v", work, err)
	}
	for _, item := range work {
		wire, err := syncer.RclonePath(item.Path)
		if err != nil {
			t.Fatal(err)
		}
		changed := wire != item.Path
		old, exists, err := store.LoadBaseline(ctx, task.ID, item.Path)
		if err != nil || exists == changed || (exists && old != baseline) || item.RetryAt.IsZero() != changed {
			t.Fatalf("unsafe upgrade of %+v, baseline=%v %v", item, old, err)
		}
		if err := store.SaveBaseline(ctx, task.ID, item.Path, baseline); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = open()
	bases, err := store.Baselines(ctx, task.ID)
	if err != nil || len(bases) != len(keys) {
		t.Fatalf("upgrade repeated on restart: %v %v", bases, err)
	}
}

func TestNameErrorsWaitForChangeAndDoNotBlockOthers(t *testing.T) {
	store, task := openTestStore(t)
	ctx := t.Context()
	const name = "bad.txt"
	enqueue := func(key string) {
		t.Helper()
		if err := store.Enqueue(ctx, task.ID, syncer.Change{Path: key, Kind: syncer.ChangeUpsert}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(key string) PendingEvent {
		t.Helper()
		items, err := store.ClaimPending(ctx, task.ID, 5, time.Now(), time.Minute)
		if err != nil || len(items) != 1 || items[0].Path != key {
			t.Fatalf("claimed=%v want=%s err=%v", items, key, err)
		}
		return items[0]
	}
	enqueue(name)
	if err := store.RetryPending(ctx, task.ID, claim(name), fmt.Errorf("cannot stat: %w", syncer.ErrPathEncoding), 0); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.NextWork(ctx, task.ID); err != nil || found {
		t.Fatal("blocked item scheduled a timer")
	}
	if pending, err := store.Pending(ctx, task.ID, 5, time.Now().Add(time.Hour)); err != nil || len(pending) != 0 {
		t.Fatal("retry scheduled for unchanged name")
	}
	queue, err := store.Queue(ctx, task.ID, 5)
	if err != nil || len(queue) != 1 || !queue[0].Blocked || queue[0].LastError == "" {
		t.Fatal("missing error in queue")
	}
	enqueue("good.txt")
	if err := store.Complete(ctx, task.ID, claim("good.txt")); err != nil {
		t.Fatal(err)
	}
	enqueue(name)
	if item := claim(name); item.Blocked || item.Attempts != 0 {
		t.Fatalf("new event did not unblock: %+v", item)
	}
}
