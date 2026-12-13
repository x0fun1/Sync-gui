package state

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"

	bolt "go.etcd.io/bbolt"
	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

// AdoptDirectories upgrades preview tasks once, before any worker can apply a deletion.
func (store *Store) AdoptDirectories(ctx context.Context, task model.Task) error {
	if err := task.Validate(); err != nil {
		return err
	}
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	mergeOnly := false
	for _, root := range []string{task.LocalRoot, task.LocalRemote} {
		if root == "" {
			continue
		}
		dir, err := os.Open(root)
		if err != nil {
			return err
		}
		_, err = dir.Readdirnames(1)
		_ = dir.Close()
		if errors.Is(err, io.EOF) {
			mergeOnly = true
		} else if err != nil {
			return err
		}
	}
	encoded, err := json.Marshal(task)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		tasks := tx.Bucket(tasksBucket)
		var previous model.Task
		if err := json.Unmarshal(tasks.Get([]byte(task.ID)), &previous); err != nil {
			return err
		}
		if previous.LocalDirectoryID != "" && (previous.LocalRemote == "" || previous.RemoteDirectoryID != "") {
			return nil
		}
		if previous.LocalRoot != task.LocalRoot || previous.LocalRemote != task.LocalRemote || previous.RemoteRoot != task.RemoteRoot || task.LocalDirectoryID == "" {
			return errors.New("任务目录已变更，无法迁移旧记录")
		}
		baselines := nestedBucket(tx, baselinesBucket, task.ID)
		if mergeOnly {
			if err := tx.Bucket(baselinesBucket).DeleteBucket([]byte(task.ID)); err != nil {
				return err
			}
			if _, err := taskBucket(tx, baselinesBucket, task.ID); err != nil {
				return err
			}
		} else {
			// An old conflict was sometimes recorded as synchronized even on backends without hashes.
			stale := map[string]bool{}
			for _, root := range [][]byte{baselinesBucket, pendingBucket, localBucket} {
				bucket := nestedBucket(tx, root, task.ID)
				if err := bucket.ForEach(func(key, _ []byte) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					if !bytes.Contains(key, []byte(".conflict-")) {
						return nil
					}
					original, signature := syncer.LegacySource(string(key))
					if original == "" || stale[original] {
						return nil
					}
					base, err := decodeBaseline(baselines.Get([]byte(original)))
					if err != nil {
						return err
					}
					digest := sha256.Sum256([]byte(base.Remote.Version))
					if base.Remote.Exists && hex.EncodeToString(digest[:4]) == signature {
						stale[original] = true
					}
					return nil
				}); err != nil {
					return err
				}
			}
			for key := range stale {
				if err := baselines.Delete([]byte(key)); err != nil {
					return err
				}
			}
		}
		return tasks.Put([]byte(task.ID), encoded)
	})
}
