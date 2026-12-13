package desktop

import (
	"errors"
	"testing"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/syncer"
)

func TestWaitingForConfirmationIsNotAnError(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task, err := model.NewTask("Archives", t.TempDir(), "test:")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	s.view.Busy = ""
	s.view.Running[task.ID] = true
	const path = "report.txt"
	for _, wait := range []uint64{0, 1} {
		if err := s.store.Enqueue(ctx, task.ID, syncer.Change{Path: path, Kind: syncer.ChangeDelete}); err != nil {
			t.Fatal(err)
		}
		jobs, err := s.store.ClaimPending(ctx, task.ID, 1, time.Now(), time.Minute)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("claim %v %v", jobs, err)
		}
		delay := time.Duration(0)
		if wait == 0 {
			delay = time.Second
		}
		if err := s.store.WaitForConfirmation(ctx, task.ID, jobs[0], wait, delay); err != nil {
			t.Fatal(err)
		}
		v := s.Status()
		if v.State != "confirming" || len(v.Issues) != 0 || len(v.Queue) != 1 || v.Queue[0].Action != "confirming" || v.Queue[0].Message == "" || v.Queue[0].Path != path || len(v.History) != 0 {
			t.Fatalf("unexpected status %+v", v)
		}
	}
	s.issue(task.ID, errors.New("网络连接失败"))
	v := s.Status()
	if v.State != "error" || len(v.History) != 1 || v.History[0].Action != "error" {
		t.Fatal("real failures must take precedence")
	}
}
