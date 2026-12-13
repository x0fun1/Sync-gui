package state

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

var activitiesBucket = []byte("activity-log")

const ActivityLimit = 5000

type Activity struct {
	ID      uint64    `json:"id"`
	Task    string    `json:"task"`
	Path    string    `json:"path"`
	Action  string    `json:"action"`
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

type ActivityPage struct {
	Items []Activity `json:"items"`
	Next  uint64     `json:"next"`
}

func (s *Store) RecordActivity(item Activity) error {
	return s.db.Update(func(tx *bolt.Tx) error { return appendActivity(tx, item) })
}

func appendActivity(tx *bolt.Tx, item Activity) error {
	b := tx.Bucket(activitiesBucket)
	id, err := b.NextSequence()
	if err != nil {
		return err
	}
	item.ID = id
	item.At = time.Now().UTC()
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	// The sequence orders concurrent completions. Keeping the action in the key
	// lets filtered pages skip unrelated entries without parsing thousands of rows.
	key := append(binary.BigEndian.AppendUint64(nil, id), item.Action...)
	if err := b.Put(key, raw); err != nil {
		return err
	}
	if id > ActivityLimit {
		oldest, _ := b.Cursor().First()
		if oldest != nil && binary.BigEndian.Uint64(oldest) <= id-ActivityLimit {
			return b.Delete(oldest)
		}
	}
	return nil
}

func matchesAction(action, filter string) bool {
	switch filter {
	case "":
		return true
	case "delete":
		return action == "deleteRemote" || action == "deleteLocal"
	default:
		return action == filter
	}
}

// Activities returns a newest-first page. The cursor is exclusive, so new
// arrivals cannot shift older pages while the user is reading them.
func (s *Store) Activities(ctx context.Context, filter, query string, before uint64, limit int) (ActivityPage, error) {
	if limit < 1 || limit > 100 {
		return ActivityPage{}, errors.New("活动记录分页大小无效")
	}
	query = strings.ToLower(strings.TrimSpace(query))
	page := ActivityPage{Items: make([]Activity, 0, limit)}
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(activitiesBucket).Cursor()
		k, v := c.Last()
		if before != 0 {
			if next, _ := c.Seek(binary.BigEndian.AppendUint64(nil, before)); next != nil {
				k, v = c.Prev()
			} else {
				k, v = c.Last()
			}
		}
		for ; k != nil; k, v = c.Prev() {
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(k) < 8 {
				return errors.New("活动记录索引无效")
			}
			if !matchesAction(string(k[8:]), filter) {
				continue
			}
			var item Activity
			if err := json.Unmarshal(v, &item); err != nil {
				return err
			}
			if query != "" && !strings.Contains(strings.ToLower(item.Path), query) && !strings.Contains(strings.ToLower(item.Task), query) && !strings.Contains(strings.ToLower(item.Message), query) {
				continue
			}
			if len(page.Items) == limit {
				page.Next = page.Items[limit-1].ID
				break
			}
			page.Items = append(page.Items, item)
		}
		return nil
	})
	return page, err
}
