package state

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

func TestConfirmedDeleteInvalidatesOnlyStaleObservations(t *testing.T) {
	for _, recreated := range []bool{false, true} {
		title := "scan_only"
		if recreated {
			title = "new_local_write"
		}
		t.Run(title, func(t *testing.T) {
			s, task := openTestStore(t)
			ctx := t.Context()
			const key = "report.txt"
			old := syncer.Snapshot{Exists: true, Version: "old"}
			if err := s.SaveBaseline(ctx, task.ID, key, syncer.Baseline{Local: old, Remote: old}); err != nil {
				t.Fatal(err)
			}
			rev, err := s.BaselineRevision(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			entries := []RemoteEntry{{Path: key, Snapshot: old}, {Path: "other.txt", Snapshot: old}}
			put := func() {
				t.Helper()
				if err := s.RecordLocalBatch(ctx, task.ID, 1, entries, rev); err != nil {
					t.Fatal(err)
				}
				if err := s.RecordRemoteBatch(ctx, task.ID, 1, entries, rev); err != nil {
					t.Fatal(err)
				}
			}
			put()
			enqueue := func(kind syncer.ChangeKind) {
				t.Helper()
				if err := s.Enqueue(ctx, task.ID, syncer.Change{Path: key, Kind: kind}); err != nil {
					t.Fatal(err)
				}
			}
			enqueue(syncer.ChangeDelete)
			claimed, err := s.ClaimPending(ctx, task.ID, 1, time.Now(), time.Minute)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("bad claim %v %v", claimed, err)
			}
			if recreated {
				enqueue(syncer.ChangeUpsert)
			}
			// A concurrent startup scan re-observes absence after the claim.
			if err := s.QueueLocalChanges(ctx, task.ID, 2); err != nil {
				t.Fatal(err)
			}
			if err := s.ConfirmDeletion(ctx, task, claimed[0], syncer.ActionDeleteRemote); err != nil {
				t.Fatal(err)
			}
			put() // late flushes must not restore deleted keys
			if err := s.db.View(func(tx *bolt.Tx) error {
				for _, root := range [][]byte{remoteBucket, localBucket} {
					b := nestedBucket(tx, root, task.ID)
					if b.Get([]byte(key)) != nil || b.Get([]byte("other.txt")) == nil {
						t.Errorf("unexpected index %s", root)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Complete(ctx, task.ID, claimed[0]); err != nil {
				t.Fatal(err)
			}
			enqueue(syncer.ChangeDelete) // watcher echo
			items, err := s.Queue(ctx, task.ID, 3)
			if err != nil || (recreated && len(items) != 1) || (!recreated && len(items) != 0) {
				t.Fatalf("unexpected work %+v %v", items, err)
			}
			if recreated {
				if items[0].ClaimedUntil.After(time.Now()) {
					t.Fatal("new event still leased")
				}
				if err := s.SaveBaseline(ctx, task.ID, key, syncer.Baseline{Local: old, Remote: old}); err != nil {
					t.Fatal(err)
				}
				if protected, err := s.RemoteAbsenceUnconfirmed(ctx, task.ID, key); err != nil || !protected {
					t.Fatal("pruned row became evidence of remote deletion")
				}
			}
		})
	}
}

func TestConfirmationSurvivesRestartAndStaleScanCannotRemoveNewGuard(t *testing.T) {
	ctx := t.Context()
	task, err := model.NewTask("test", t.TempDir(), "test:")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	if err := s.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	const key = "example.txt"
	if err := s.ConfirmDeletion(ctx, task, PendingEvent{Path: key}, syncer.ActionDeleteRemote); err != nil {
		t.Fatal(err)
	}
	guards := func() map[string]uint64 {
		t.Helper()
		rev, err := s.BaselineRevision(task.ID)
		if err != nil {
			t.Fatal(err)
		}
		g, err := s.RecentDeletions(ctx, task.ID, rev)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	first := guards()
	if first[key] == 0 {
		t.Fatal("missing guard")
	}
	if err := s.Enqueue(ctx, task.ID, syncer.Change{Path: "old-queue.txt", Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	if err := s.Retry(ctx, task.ID, "old-queue.txt", errors.New("文件状态与云端列表不一致，等待再次核对"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	if guards()[key] != first[key] {
		t.Fatal("lost deletion guard")
	}
	ready, err := s.Pending(ctx, task.ID, 5, time.Now())
	if err != nil || len(ready) != 1 || !ready[0].Confirming || ready[0].LastError != "" || ready[0].Attempts != 0 {
		t.Fatalf("old wait not migrated: %+v %v", ready, err)
	}
	if err := s.ConfirmDeletion(ctx, task, PendingEvent{Path: key}, syncer.ActionDeleteLocal); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireDeletions(ctx, task.ID, first); err != nil {
		t.Fatal(err)
	}
	if guards()[key] <= first[key] {
		t.Fatal("stale scan removed newer deletion")
	}
	if err := s.RetireDeletions(ctx, task.ID, guards()); err != nil {
		t.Fatal(err)
	}
	if len(guards()) != 0 {
		t.Fatal("guard not retired")
	}
}
