package state

import (
	"context"
	"fmt"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestActivityRetentionFiltersAndPagination(t *testing.T) {
	s, _ := openTestStore(t)
	ctx := context.Background()
	if err := s.db.Update(func(tx *bolt.Tx) error {
		for i := 1; i <= ActivityLimit+5; i++ {
			action := "upload"
			if i%2 == 0 {
				action = "deleteRemote"
			} else if i%3 == 0 {
				action = "deleteLocal"
			}
			if err := appendActivity(tx, Activity{Task: "My Task", Action: action, Path: fmt.Sprintf("资料/Book%04d.txt", i)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.Activities(ctx, "delete", "my task", 0, 50)
	if err != nil || len(first.Items) != 50 || first.Next == 0 {
		t.Fatalf("bad page %+v %v", first, err)
	}
	if err := s.RecordActivity(Activity{Task: "My Task", Action: "deleteLocal", Path: "later"}); err != nil {
		t.Fatal(err)
	}
	next, err := s.Activities(ctx, "delete", "my task", first.Next, 50)
	if err != nil || len(next.Items) != 50 {
		t.Fatalf("bad continuation: %v %v", next, err)
	}
	expected := ActivityLimit + 5
	for _, item := range append(first.Items, next.Items...) {
		for expected%2 != 0 && expected%3 != 0 {
			expected--
		}
		if item.ID != uint64(expected) {
			t.Fatalf("expected %d, got %+v", expected, item)
		}
		expected--
	}
	for _, tc := range []struct {
		filter, query string
		count         int
	}{
		{"", "Book0006.txt", 0}, {"", "资料/BOOK0007.txt", 1}, {"deleteLocal", "later", 1}, {"deleteRemote", "later", 0}, {"delete", "Book0008", 1}, {"upload", "Book0008", 0},
	} {
		page, err := s.Activities(ctx, tc.filter, tc.query, 0, 50)
		if err != nil || len(page.Items) != tc.count || page.Next != 0 {
			t.Fatalf("%+v: %+v %v", tc, page, err)
		}
	}
	if err := s.db.View(func(tx *bolt.Tx) error {
		if got := tx.Bucket(activitiesBucket).Stats().KeyN; got != ActivityLimit {
			return fmt.Errorf("retained %d rows", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
