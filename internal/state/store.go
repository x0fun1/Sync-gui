package state

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

var (
	tasksBucket     = []byte("tasks")
	baselinesBucket = []byte("baselines")
	localBucket     = []byte("local-snapshots")
	remoteBucket    = []byte("remote-snapshots")
	pendingBucket   = []byte("pending-events")
	metadataBucket  = []byte("task-metadata")
)

type Store struct {
	db    *bolt.DB
	scans sync.Map // task ID -> *atomic.Uint64, successful listings in this process
}

type BaselineEntry struct {
	Path     string
	Baseline syncer.Baseline
}

type RemoteEntry struct {
	Path     string
	Snapshot syncer.Snapshot
}

type PendingEvent struct {
	Path         string            `json:"path"`
	Kind         syncer.ChangeKind `json:"kind"`
	IsDir        bool              `json:"isDir,omitempty"`
	Attempts     int               `json:"attempts,omitempty"`
	RetryAt      time.Time         `json:"retryAt,omitempty"`
	ClaimedUntil time.Time         `json:"claimedUntil,omitempty"`
	Revision     uint64            `json:"revision"`
	LastError    string            `json:"lastError,omitempty"`
	Blocked      bool              `json:"blocked,omitempty"`
	Confirming   bool              `json:"confirming,omitempty"`
	WaitScan     uint64            `json:"waitScan,omitempty"`
	Checks       int               `json:"checks,omitempty"`
	// A watcher event during a claim must survive even if a scan also
	// requeues this path. A stale listing alone can be retired on deletion.
	WatchRevision uint64 `json:"watchRevision,omitempty"`
}

type remoteRecord struct {
	Epoch    uint64          `json:"epoch"`
	Snapshot syncer.Snapshot `json:"snapshot"`
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	database, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	store := &Store{db: database}
	if err := database.Update(func(tx *bolt.Tx) error {
		for _, bucket := range [][]byte{tasksBucket, baselinesBucket, localBucket, remoteBucket, pendingBucket, metadataBucket, activitiesBucket} {
			if _, err := tx.CreateBucketIfNotExists(bucket); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		database.Close()
		return nil, err
	}
	if err := store.recoverQueue(); err != nil {
		database.Close()
		return nil, err
	}
	return store, nil
}

func (store *Store) Close() error {
	return store.db.Close()
}

func (store *Store) recoverQueue() error {
	return store.db.Update(func(tx *bolt.Tx) error {
		upgrading := tx.Bucket(metadataBucket).Get(encodingVersionKey) == nil
		if upgrading {
			if err := upgradePathEncoding(tx); err != nil {
				return err
			}
		}
		root := tx.Bucket(pendingBucket)
		return root.ForEach(func(taskID, value []byte) error {
			if value != nil {
				return nil
			}
			bucket := root.Bucket(taskID)
			type record struct {
				key     []byte
				encoded []byte
			}
			records := make([]record, 0)
			if err := bucket.ForEach(func(key, value []byte) error {
				var item PendingEvent
				if err := json.Unmarshal(value, &item); err != nil {
					return err
				}
				// Retry a previously blocked name once after restarting. Wake up
				// old failed uploads immediately if their wire spelling changed.
				if item.LastError == "文件状态与云端列表不一致，等待再次核对" {
					item.Confirming = true
					item.Attempts = 0
				}
				if item.ClaimedUntil.IsZero() && !item.Blocked && !item.Confirming {
					if !upgrading || item.RetryAt.IsZero() {
						return nil
					}
					wire, err := syncer.RclonePath(item.Path)
					if err != nil || wire == item.Path {
						return nil
					}
				}
				item.ClaimedUntil = time.Time{}
				item.WaitScan = 0
				item.Blocked = false
				item.RetryAt = time.Time{}
				item.LastError = ""
				encoded, err := json.Marshal(item)
				if err != nil {
					return err
				}
				records = append(records, record{key: append([]byte(nil), key...), encoded: encoded})
				return nil
			}); err != nil {
				return err
			}
			for _, record := range records {
				if err := bucket.Put(record.key, record.encoded); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func (store *Store) SaveTask(ctx context.Context, task model.Task) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := task.Validate(); err != nil {
		return err
	}
	encoded, err := json.Marshal(task)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(tasksBucket).Put([]byte(task.ID), encoded); err != nil {
			return err
		}
		for _, root := range [][]byte{baselinesBucket, localBucket, remoteBucket, pendingBucket, metadataBucket} {
			if _, err := tx.Bucket(root).CreateBucketIfNotExists([]byte(task.ID)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store *Store) Tasks(ctx context.Context) ([]model.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tasks := make([]model.Task, 0)
	err := store.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(tasksBucket).ForEach(func(_, value []byte) error {
			var task model.Task
			if err := json.Unmarshal(value, &task); err != nil {
				return err
			}
			tasks = append(tasks, task)
			return nil
		})
	})
	return tasks, err
}

func (store *Store) RecordTaskError(ctx context.Context, taskID string, cause error) error {
	if cause == nil {
		return errors.New("task error is required")
	}
	return store.updateTask(ctx, taskID, func(task *model.Task) {
		task.LastError = cause.Error()
	})
}

func (store *Store) RecordTaskSuccess(ctx context.Context, taskID string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return store.updateTask(ctx, taskID, func(task *model.Task) {
		task.LastSuccessfulSyncAt = at.UTC()
		task.LastError = ""
	})
}

func (store *Store) updateTask(ctx context.Context, taskID string, update func(*model.Task)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(tasksBucket)
		encoded := bucket.Get([]byte(taskID))
		if encoded == nil {
			return bolterrors.ErrBucketNotFound
		}
		var task model.Task
		if err := json.Unmarshal(encoded, &task); err != nil {
			return err
		}
		update(&task)
		encoded, err := json.Marshal(task)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(taskID), encoded)
	})
}

func (store *Store) DeleteTask(ctx context.Context, taskID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store.scans.Delete(taskID)
	return store.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(tasksBucket).Delete([]byte(taskID)); err != nil {
			return err
		}
		for _, root := range [][]byte{baselinesBucket, localBucket, remoteBucket, pendingBucket, metadataBucket} {
			if err := tx.Bucket(root).DeleteBucket([]byte(taskID)); err != nil && !errors.Is(err, bolterrors.ErrBucketNotFound) {
				return err
			}
		}
		return nil
	})
}

func (store *Store) LoadBaseline(ctx context.Context, taskID, relativePath string) (syncer.Baseline, bool, error) {
	if err := ctx.Err(); err != nil {
		return syncer.Baseline{}, false, err
	}
	cleanPath, err := syncer.NormalizeRelativePath(relativePath)
	if err != nil {
		return syncer.Baseline{}, false, err
	}
	var baseline syncer.Baseline
	found := false
	err = store.db.View(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, baselinesBucket, taskID)
		if bucket == nil {
			return nil
		}
		encoded := bucket.Get([]byte(cleanPath))
		if encoded == nil {
			return nil
		}
		found = true
		return json.Unmarshal(encoded, &baseline)
	})
	return baseline, found, err
}

func (store *Store) SaveBaseline(ctx context.Context, taskID, relativePath string, baseline syncer.Baseline) error {
	return store.saveBaseline(ctx, taskID, relativePath, baseline, nil, nil)
}

// SaveTransfer commits the confirmed result and its activity together. A
// replay after a crash sees the new baseline and will not record a second copy.
func (store *Store) SaveTransfer(ctx context.Context, task model.Task, relativePath string, baseline syncer.Baseline, action syncer.Action) error {
	label := action.ActivityName()
	if label == "" {
		return errors.New("invalid transfer action")
	}
	return store.saveBaseline(ctx, task.ID, relativePath, baseline, &Activity{Task: task.Name, Path: relativePath, Action: label}, nil)
}

func (store *Store) saveBaseline(ctx context.Context, taskID, relativePath string, baseline syncer.Baseline, activity *Activity, claim *PendingEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanPath, err := syncer.NormalizeRelativePath(relativePath)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(baseline)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket, err := taskBucket(tx, baselinesBucket, taskID)
		if err != nil {
			return err
		}
		if _, err := bucket.NextSequence(); err != nil {
			return err
		}
		if activity != nil {
			if err := appendActivity(tx, *activity); err != nil {
				return err
			}
		}
		if !baseline.Local.Exists && !baseline.Remote.Exists {
			if activity != nil || claim != nil {
				if err := invalidateDeletedPath(tx, taskID, []byte(cleanPath), bucket.Sequence(), claim); err != nil {
					return err
				}
			}
			return bucket.Delete([]byte(cleanPath))
		}
		return bucket.Put([]byte(cleanPath), encoded)
	})
}

func (store *Store) Baselines(ctx context.Context, taskID string) ([]BaselineEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries := make([]BaselineEntry, 0)
	err := store.db.View(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, baselinesBucket, taskID)
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(key, value []byte) error {
			var baseline syncer.Baseline
			if err := json.Unmarshal(value, &baseline); err != nil {
				return err
			}
			entries = append(entries, BaselineEntry{Path: string(key), Baseline: baseline})
			return nil
		})
	})
	return entries, err
}

func (store *Store) NextRemoteEpoch(ctx context.Context, taskID string) (uint64, error) {
	return store.nextEpoch(ctx, taskID, "remote-epoch")
}

func (store *Store) NextLocalEpoch(ctx context.Context, taskID string) (uint64, error) {
	return store.nextEpoch(ctx, taskID, "local-epoch")
}

func (store *Store) nextEpoch(ctx context.Context, taskID, key string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var epoch uint64
	err := store.db.Update(func(tx *bolt.Tx) error {
		bucket, err := taskBucket(tx, metadataBucket, taskID)
		if err != nil {
			return err
		}
		current := bucket.Get([]byte(key))
		if len(current) == 8 {
			epoch = binary.BigEndian.Uint64(current)
		}
		epoch++
		var encoded [8]byte
		binary.BigEndian.PutUint64(encoded[:], epoch)
		return bucket.Put([]byte(key), encoded[:])
	})
	return epoch, err
}

func (store *Store) RecordRemoteEntries(ctx context.Context, taskID string, epoch uint64, entries []RemoteEntry) error {
	rev, err := store.BaselineRevision(taskID)
	if err != nil {
		return err
	}
	return store.RecordRemoteBatch(ctx, taskID, epoch, entries, rev)
}

func (store *Store) RecordRemoteBatch(ctx context.Context, taskID string, epoch uint64, entries []RemoteEntry, started uint64) error {
	return store.recordEntries(ctx, remoteBucket, taskID, epoch, entries, started)
}

func (store *Store) RecordLocalEntries(ctx context.Context, taskID string, epoch uint64, entries []RemoteEntry) error {
	rev, err := store.BaselineRevision(taskID)
	if err != nil {
		return err
	}
	return store.RecordLocalBatch(ctx, taskID, epoch, entries, rev)
}

func (store *Store) RecordLocalBatch(ctx context.Context, taskID string, epoch uint64, entries []RemoteEntry, started uint64) error {
	return store.recordEntries(ctx, localBucket, taskID, epoch, entries, started)
}

func (store *Store) recordEntries(ctx context.Context, root []byte, taskID string, epoch uint64, entries []RemoteEntry, started uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	encoded := make([][]byte, len(entries))
	paths := make([]string, len(entries))
	for index, entry := range entries {
		cleanPath, err := syncer.NormalizeRelativePath(entry.Path)
		if err != nil || cleanPath == "." {
			if err == nil {
				err = errors.New("remote entry cannot refer to the sync root")
			}
			return fmt.Errorf("invalid remote entry path %q: %w", entry.Path, err)
		}
		paths[index] = cleanPath
		encoded[index], err = json.Marshal(remoteRecord{Epoch: epoch, Snapshot: entry.Snapshot})
		if err != nil {
			return err
		}
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket, err := taskBucket(tx, root, taskID)
		if err != nil {
			return err
		}
		deleted := deletions(tx, taskID)
		for index, relativePath := range paths {
			if deleted != nil && deletionRevision(deleted, []byte(relativePath)) > started {
				continue
			}
			if err := bucket.Put([]byte(relativePath), encoded[index]); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store *Store) QueueRemoteChanges(ctx context.Context, taskID string, epoch uint64) error {
	return store.QueueRemoteBatches(ctx, taskID, map[uint64]bool{epoch: true})
}

func (store *Store) RemoteListed(ctx context.Context, taskID, relativePath string) (bool, error) {
	return store.remoteGuard(ctx, taskID, relativePath, false)
}

// A locally pruned index row is not independent evidence for deleting a
// recreated file. Only a subsequent complete listing releases that guard.
func (store *Store) RemoteAbsenceUnconfirmed(ctx context.Context, taskID, relativePath string) (bool, error) {
	return store.remoteGuard(ctx, taskID, relativePath, true)
}

func (store *Store) remoteGuard(ctx context.Context, taskID, relativePath string, protectRecreation bool) (bool, error) {
	var listed bool
	err := store.db.View(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current := nestedBucket(tx, remoteBucket, taskID)
		if current == nil {
			return bolterrors.ErrBucketNotFound
		}
		listed = current.Get([]byte(relativePath)) != nil
		if protectRecreation && !listed {
			b := deletions(tx, taskID)
			listed = b != nil && b.Get([]byte(relativePath)) != nil
		}
		return nil
	})
	return listed, err
}

func (store *Store) BaselineRevision(taskID string) (uint64, error) {
	var revision uint64
	err := store.db.View(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, baselinesBucket, taskID)
		if bucket == nil {
			return bolterrors.ErrBucketNotFound
		}
		revision = bucket.Sequence()
		return nil
	})
	return revision, err
}

func (store *Store) QueueRemoteBatches(ctx context.Context, taskID string, epochs map[uint64]bool) error {
	return store.queueSnapshotChanges(ctx, taskID, remoteBucket, epochs, false)
}

func (store *Store) QueueLocalChanges(ctx context.Context, taskID string, epoch uint64) error {
	return store.queueSnapshotChanges(ctx, taskID, localBucket, map[uint64]bool{epoch: true}, true)
}

func (store *Store) queueSnapshotChanges(ctx context.Context, taskID string, snapshotRoot []byte, epochs map[uint64]bool, local bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		baselines := nestedBucket(tx, baselinesBucket, taskID)
		current := nestedBucket(tx, snapshotRoot, taskID)
		pending, err := taskBucket(tx, pendingBucket, taskID)
		if err != nil {
			return err
		}
		if baselines == nil || current == nil {
			return nil
		}
		currentCursor := current.Cursor()
		for key, value := currentCursor.First(); key != nil; {
			if err := ctx.Err(); err != nil {
				return err
			}
			var record remoteRecord
			if err := json.Unmarshal(value, &record); err != nil {
				return err
			}
			if !epochs[record.Epoch] {
				resume := append([]byte(nil), key...)
				if err := currentCursor.Delete(); err != nil {
					return err
				}
				key, value = currentCursor.Seek(resume)
				continue
			}
			baseline, err := decodeBaseline(baselines.Get(key))
			if err != nil {
				return err
			}
			previous := baseline.Remote
			if local {
				previous = baseline.Local
			}
			if !syncer.SameVersion(record.Snapshot, previous) || baseline.Diverged() {
				if err := enqueueScan(pending, key, syncer.ChangeUpsert); err != nil {
					return err
				}
			}
			key, value = currentCursor.Next()
		}
		baselineCursor := baselines.Cursor()
		for key, value := baselineCursor.First(); key != nil; key, value = baselineCursor.Next() {
			if err := ctx.Err(); err != nil {
				return err
			}
			if current.Get(key) != nil || syncer.IsInternalPath(string(key)) {
				continue
			}
			baseline, err := decodeBaseline(value)
			if err != nil {
				return err
			}
			if (local && baseline.Local.Exists) || (!local && baseline.Remote.Exists) {
				if err := enqueueScan(pending, key, syncer.ChangeDelete); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (store *Store) Enqueue(ctx context.Context, taskID string, change syncer.Change) error {
	return store.EnqueueBatch(ctx, taskID, []syncer.Change{change})
}

func (store *Store) EnqueueBatch(ctx context.Context, taskID string, changes []syncer.Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	items := make([]PendingEvent, len(changes))
	for index, change := range changes {
		cleanPath, err := syncer.NormalizeRelativePath(change.Path)
		if err != nil {
			return err
		}
		items[index] = PendingEvent{Path: cleanPath, Kind: change.Kind, IsDir: change.IsDir}
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket, err := taskBucket(tx, pendingBucket, taskID)
		if err != nil {
			return err
		}
		recent := deletions(tx, taskID)
		bases := nestedBucket(tx, baselinesBucket, taskID)
		for _, item := range items {
			// The local watcher also reports removals made by the engine.
			// A later upsert or a new pair must still be independently checked.
			if recent != nil && bases != nil && item.Kind == syncer.ChangeDelete && !item.IsDir {
				key := []byte(item.Path)
				if recent.Get(key) != nil && bases.Get(key) == nil {
					continue
				}
			}
			if err := enqueue(bucket, item); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store *Store) EnqueueSubtreeDelete(ctx context.Context, taskID, relativePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanPath, err := syncer.NormalizeRelativePath(relativePath)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		baselines := nestedBucket(tx, baselinesBucket, taskID)
		if baselines == nil {
			return nil
		}
		pending, err := taskBucket(tx, pendingBucket, taskID)
		if err != nil {
			return err
		}
		prefix := []byte(cleanPath + "/")
		if cleanPath == "." {
			prefix = nil
		}
		if baselines.Get([]byte(cleanPath)) != nil {
			if err := enqueue(pending, PendingEvent{Path: cleanPath, Kind: syncer.ChangeDelete}); err != nil {
				return err
			}
		}
		cursor := baselines.Cursor()
		for key, _ := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, _ = cursor.Next() {
			if err := ctx.Err(); err != nil {
				return err
			}
			if syncer.IsInternalPath(string(key)) {
				continue
			}
			if err := enqueue(pending, PendingEvent{Path: string(key), Kind: syncer.ChangeDelete}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store *Store) NextWork(ctx context.Context, taskID string) (time.Time, bool, error) {
	var next time.Time
	var found bool
	err := store.db.View(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return nil
		}
		now := time.Now()
		cursor := bucket.Cursor()
		for _, value := cursor.First(); value != nil; _, value = cursor.Next() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var item PendingEvent
			if err := json.Unmarshal(value, &item); err != nil {
				return err
			}
			due := item.RetryAt
			if item.Blocked || (item.WaitScan != 0 && item.WaitScan > store.ScanNumber(taskID)) {
				continue
			}
			if item.ClaimedUntil.After(due) {
				due = item.ClaimedUntil
			}
			if !found || due.Before(next) {
				next, found = due, true
			}
			if !due.After(now) {
				break
			}
		}
		return nil
	})
	return next, found, err
}

func (store *Store) Pending(ctx context.Context, taskID string, limit int, now time.Time) ([]PendingEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 {
		return nil, errors.New("pending event limit must be positive")
	}
	items := make([]PendingEvent, 0, limit)
	err := store.db.View(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return nil
		}
		cursor := bucket.Cursor()
		for _, value := cursor.First(); value != nil && len(items) < limit; _, value = cursor.Next() {
			var item PendingEvent
			if err := json.Unmarshal(value, &item); err != nil {
				return err
			}
			if !item.Blocked && (item.WaitScan == 0 || item.WaitScan <= store.ScanNumber(taskID)) && (item.RetryAt.IsZero() || !item.RetryAt.After(now)) && !item.ClaimedUntil.After(now) {
				items = append(items, item)
			}
		}
		return nil
	})
	return items, err
}

func (store *Store) ClaimPending(ctx context.Context, taskID string, limit int, now time.Time, lease time.Duration) ([]PendingEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 {
		return nil, errors.New("pending event limit must be positive")
	}
	if lease <= 0 {
		return nil, errors.New("pending event lease must be positive")
	}
	items := make([]PendingEvent, 0, limit)
	err := store.db.Update(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return nil
		}
		keys := make([][]byte, 0, limit)
		cursor := bucket.Cursor()
		for key, value := cursor.First(); key != nil && len(items) < limit; key, value = cursor.Next() {
			var item PendingEvent
			if err := json.Unmarshal(value, &item); err != nil {
				return err
			}
			if item.Blocked || (item.WaitScan != 0 && item.WaitScan > store.ScanNumber(taskID)) || item.RetryAt.After(now) || item.ClaimedUntil.After(now) {
				continue
			}
			item.ClaimedUntil = now.Add(lease).UTC()
			items = append(items, item)
			keys = append(keys, append([]byte(nil), key...))
		}
		for index, item := range items {
			encoded, err := json.Marshal(item)
			if err != nil {
				return err
			}
			if err := bucket.Put(keys[index], encoded); err != nil {
				return err
			}
		}
		return nil
	})
	return items, err
}

func (store *Store) Complete(ctx context.Context, taskID string, item PendingEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.updatePending(ctx, taskID, item, func(bucket *bolt.Bucket, current PendingEvent) error {
		return bucket.Delete([]byte(item.Path))
	})
}

func (store *Store) ReleasePending(ctx context.Context, taskID string, item PendingEvent) error {
	return store.updatePending(ctx, taskID, item, func(bucket *bolt.Bucket, current PendingEvent) error {
		current.ClaimedUntil = time.Time{}
		encoded, err := json.Marshal(current)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(item.Path), encoded)
	})
}

func (store *Store) RetryPending(ctx context.Context, taskID string, item PendingEvent, cause error, delay time.Duration) error {
	if cause == nil {
		return errors.New("retry cause is required")
	}
	return store.updatePending(ctx, taskID, item, func(bucket *bolt.Bucket, current PendingEvent) error {
		current.Attempts++
		current.Confirming = false
		current.WaitScan = 0
		current.Checks = 0
		current.LastError = cause.Error()
		current.Blocked = errors.Is(cause, syncer.ErrPathEncoding)
		if current.Blocked {
			current.RetryAt = time.Time{}
		} else {
			current.RetryAt = time.Now().Add(delay).UTC()
		}
		current.ClaimedUntil = time.Time{}
		encoded, err := json.Marshal(current)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(item.Path), encoded)
	})
}

func (store *Store) updatePending(ctx context.Context, taskID string, item PendingEvent, update func(*bolt.Bucket, PendingEvent) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanPath, err := syncer.NormalizeRelativePath(item.Path)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return nil
		}
		encoded := bucket.Get([]byte(cleanPath))
		if encoded == nil {
			return nil
		}
		var current PendingEvent
		if err := json.Unmarshal(encoded, &current); err != nil {
			return err
		}
		if current.Revision != item.Revision {
			if !item.ClaimedUntil.IsZero() && current.ClaimedUntil.Equal(item.ClaimedUntil) {
				current.ClaimedUntil = time.Time{}
				updated, err := json.Marshal(current)
				if err != nil {
					return err
				}
				return bucket.Put([]byte(cleanPath), updated)
			}
			return nil
		}
		if !current.ClaimedUntil.Equal(item.ClaimedUntil) {
			return nil
		}
		return update(bucket, current)
	})
}

func (store *Store) Ack(ctx context.Context, taskID, relativePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanPath, err := syncer.NormalizeRelativePath(relativePath)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return nil
		}
		return bucket.Delete([]byte(cleanPath))
	})
}

func (store *Store) Retry(ctx context.Context, taskID, relativePath string, cause error, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanPath, err := syncer.NormalizeRelativePath(relativePath)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return bolterrors.ErrBucketNotFound
		}
		encoded := bucket.Get([]byte(cleanPath))
		if encoded == nil {
			return nil
		}
		var item PendingEvent
		if err := json.Unmarshal(encoded, &item); err != nil {
			return err
		}
		item.Attempts++
		item.LastError = cause.Error()
		item.RetryAt = time.Now().Add(delay).UTC()
		encoded, err := json.Marshal(item)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(cleanPath), encoded)
	})
}

func taskBucket(tx *bolt.Tx, root []byte, taskID string) (*bolt.Bucket, error) {
	return tx.Bucket(root).CreateBucketIfNotExists([]byte(taskID))
}

func nestedBucket(tx *bolt.Tx, root []byte, taskID string) *bolt.Bucket {
	return tx.Bucket(root).Bucket([]byte(taskID))
}

func enqueueScan(bucket *bolt.Bucket, key []byte, kind syncer.ChangeKind) error {
	if raw := bucket.Get(key); raw != nil {
		var current PendingEvent
		if err := json.Unmarshal(raw, &current); err != nil {
			return err
		}
		if current.ClaimedUntil.IsZero() {
			return nil
		}
	}
	return enqueueSource(bucket, PendingEvent{Path: string(key), Kind: kind}, true)
}

func enqueue(bucket *bolt.Bucket, item PendingEvent) error {
	return enqueueSource(bucket, item, false)
}

func enqueueSource(bucket *bolt.Bucket, item PendingEvent, scan bool) error {
	if encoded := bucket.Get([]byte(item.Path)); encoded != nil {
		var current PendingEvent
		if err := json.Unmarshal(encoded, &current); err != nil {
			return err
		}
		if !current.Blocked && !current.Confirming && current.Kind == item.Kind && current.IsDir == item.IsDir && current.ClaimedUntil.IsZero() && current.RetryAt.IsZero() {
			return nil
		}
		item.Revision = current.Revision + 1
		item.ClaimedUntil = current.ClaimedUntil
		if !item.ClaimedUntil.IsZero() {
			item.WatchRevision = current.WatchRevision
			if !scan {
				item.WatchRevision = item.Revision
			}
		}
	} else {
		item.Revision = 1
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		return err
	}
	return bucket.Put([]byte(item.Path), encoded)
}

func decodeBaseline(encoded []byte) (syncer.Baseline, error) {
	var baseline syncer.Baseline
	if len(encoded) == 0 {
		return baseline, nil
	}
	if err := json.Unmarshal(encoded, &baseline); err != nil {
		return syncer.Baseline{}, err
	}
	return baseline, nil
}
