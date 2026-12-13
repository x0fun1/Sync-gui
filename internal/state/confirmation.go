package state

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

var deletedPaths = []byte("deleted-paths")

// ConfirmDeletion updates only this path. ActionNoop retires a stale queue
// entry for two absent, unpaired copies without inventing a deletion event.
func (s *Store) ConfirmDeletion(ctx context.Context, task model.Task, item PendingEvent, action syncer.Action) error {
	var activity *Activity
	switch action {
	case syncer.ActionDeleteLocal, syncer.ActionDeleteRemote:
		activity = &Activity{Task: task.Name, Path: item.Path, Action: action.ActivityName()}
	case syncer.ActionNoop:
	default:
		return errors.New("invalid deletion action")
	}
	return s.saveBaseline(ctx, task.ID, item.Path, syncer.Baseline{}, activity, &item)
}

func deletions(tx *bolt.Tx, taskID string) *bolt.Bucket {
	if meta := nestedBucket(tx, metadataBucket, taskID); meta != nil {
		return meta.Bucket(deletedPaths)
	}
	return nil
}

func deletionRevision(b *bolt.Bucket, key []byte) uint64 {
	v := b.Get(key)
	if len(v) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(v)
}

func invalidateDeletedPath(tx *bolt.Tx, taskID string, key []byte, revision uint64, claim *PendingEvent) error {
	for _, root := range [][]byte{remoteBucket, localBucket} {
		if b := nestedBucket(tx, root, taskID); b != nil {
			if err := b.Delete(key); err != nil {
				return err
			}
		}
	}
	meta, err := taskBucket(tx, metadataBucket, taskID)
	if err != nil {
		return err
	}
	deleted, err := meta.CreateBucketIfNotExists(deletedPaths)
	if err != nil {
		return err
	}
	if err := deleted.Put(key, binary.BigEndian.AppendUint64(nil, revision)); err != nil {
		return err
	}
	if claim == nil || claim.ClaimedUntil.IsZero() {
		return nil
	}
	q := nestedBucket(tx, pendingBucket, taskID)
	if q == nil {
		return nil
	}
	raw := q.Get(key)
	if raw == nil {
		return nil
	}
	var latest PendingEvent
	if err := json.Unmarshal(raw, &latest); err != nil {
		return err
	}
	// Preserve any new local write even if another scan subsequently
	// observed a deletion. The watcher may echo our own file removal.
	removeEcho := latest.WatchRevision == latest.Revision && latest.Kind == syncer.ChangeDelete && !latest.IsDir
	if latest.ClaimedUntil.Equal(claim.ClaimedUntil) && latest.Revision > claim.Revision && (latest.WatchRevision <= claim.Revision || removeEcho) {
		latest.Revision = claim.Revision
		latest.WatchRevision = claim.WatchRevision
		data, err := json.Marshal(latest)
		if err != nil {
			return err
		}
		return q.Put(key, data)
	}
	return nil
}

// Snapshot only the exceptions to the batch digest cache, not the full index.
func (s *Store) RecentDeletions(ctx context.Context, taskID string, revision uint64) (map[string]uint64, error) {
	var paths map[string]uint64
	err := s.db.View(func(tx *bolt.Tx) error {
		b := deletions(tx, taskID)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(v) == 8 && binary.BigEndian.Uint64(v) <= revision {
				if paths == nil {
					paths = make(map[string]uint64)
				}
				paths[string(k)] = binary.BigEndian.Uint64(v)
			}
			return nil
		})
	})
	return paths, err
}

// A later complete listing retires the marker. Stale hits remain guarded
// until the backend catches up or an independent stat finds a new file.
func (s *Store) RetireDeletions(ctx context.Context, taskID string, paths map[string]uint64) error {
	if len(paths) == 0 {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := deletions(tx, taskID)
		if b == nil {
			return nil
		}
		for path, rev := range paths {
			if err := ctx.Err(); err != nil {
				return err
			}
			key := []byte(path)
			if deletionRevision(b, key) == rev {
				if err := b.Delete(key); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Listing generations are per task and do not require writes on idle polls.
// On reopening the database all outstanding confirmations become eligible.
func (s *Store) ScanNumber(taskID string) uint64 {
	if seq, ok := s.scans.Load(taskID); ok {
		return seq.(*atomic.Uint64).Load()
	}
	return 0
}

func (s *Store) ScanFinished(taskID string) {
	seq, ok := s.scans.Load(taskID)
	if !ok {
		seq, _ = s.scans.LoadOrStore(taskID, new(atomic.Uint64))
	}
	seq.(*atomic.Uint64).Add(1)
}

func (s *Store) WaitForConfirmation(ctx context.Context, taskID string, item PendingEvent, scan uint64, delay time.Duration) error {
	return s.updatePending(ctx, taskID, item, func(b *bolt.Bucket, p PendingEvent) error {
		p.Confirming = true
		p.WaitScan = scan
		p.LastError = ""
		p.ClaimedUntil = time.Time{}
		p.RetryAt = time.Time{}
		if delay > 0 {
			p.RetryAt = time.Now().Add(delay).UTC()
			p.Checks++
		}
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		return b.Put([]byte(p.Path), data)
	})
}
