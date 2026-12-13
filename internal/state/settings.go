package state

import (
	"context"
	"encoding/json"
	"errors"

	bolt "go.etcd.io/bbolt"

	"rclone-gui/internal/config"
)

var preferencesBucket = []byte("preferences")
var settingsKey = []byte("settings")

func (store *Store) Settings() (config.Settings, error) {
	settings := config.DefaultSettings()
	err := store.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(preferencesBucket)
		if bucket == nil {
			return nil
		}
		raw := bucket.Get(settingsKey)
		if raw == nil {
			return nil
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			return err
		}
		return settings.Validate()
	})
	return settings, err
}

func (store *Store) SaveSettings(settings config.Settings) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return store.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(preferencesBucket)
		if err != nil {
			return err
		}
		return bucket.Put(settingsKey, raw)
	})
}

func (store *Store) Queue(ctx context.Context, taskID string, limit int) ([]PendingEvent, error) {
	if limit < 1 {
		return nil, errors.New("queue limit must be positive")
	}
	var queue []PendingEvent
	err := store.db.View(func(tx *bolt.Tx) error {
		bucket := nestedBucket(tx, pendingBucket, taskID)
		if bucket == nil {
			return nil
		}
		cursor := bucket.Cursor()
		for _, value := cursor.First(); value != nil && len(queue) < limit; _, value = cursor.Next() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var item PendingEvent
			if err := json.Unmarshal(value, &item); err != nil {
				return err
			}
			queue = append(queue, item)
		}
		return nil
	})
	return queue, err
}
