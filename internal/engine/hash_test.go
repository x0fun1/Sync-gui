package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

type withoutHash struct {
	Remote
	checks int
}

func (backend *withoutHash) Stat(ctx context.Context, root, key string) (rclone.Entry, error) {
	item, err := backend.Remote.Stat(ctx, root, key)
	item.Hashes = nil
	return item, err
}

func (backend *withoutHash) HashFile(ctx context.Context, root, key, reference string) (string, error) {
	backend.checks++
	return backend.Remote.HashFile(ctx, root, key, reference)
}

func TestVerifyOnlyAtRiskFilesWithoutBackendHashes(t *testing.T) {
	eng, task := integrationPair(t)
	missing := &withoutHash{Remote: eng.Remote}
	eng.Remote = missing
	const key = "文件：验证/单个？文件.txt"
	stamp := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	left := writeVersion(t, task.LocalRoot, key, "AAAA", stamp)
	right := writeVersion(t, task.RemoteRoot, key, "AAAA", stamp)
	process := func() {
		t.Helper()
		if err := eng.processEvent(t.Context(), task, state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}); err != nil {
			t.Fatal(err)
		}
	}
	process()
	if missing.checks != 1 {
		t.Fatalf("expected first comparison, got %d", missing.checks)
	}
	process()
	if missing.checks != 1 {
		t.Fatal("repeated download of unchanged file")
	}
	writeVersion(t, task.LocalRoot, key, "BBBB", stamp.Add(-time.Hour))
	writeVersion(t, task.RemoteRoot, key, "AAAA", stamp.Add(time.Hour))
	process()
	if !fileContains(left, "BBBB") || !fileContains(right, "BBBB") {
		t.Fatal("newer timestamp hid unchanged bytes")
	}
	info, err := os.Stat(right)
	if err != nil {
		t.Fatal(err)
	}
	writeVersion(t, task.RemoteRoot, key, "CCCC", info.ModTime())
	if err := os.Remove(left); err != nil {
		t.Fatal(err)
	}
	before := missing.checks
	process()
	if missing.checks != before+1 || !fileContains(right, "CCCC") || !fileContains(left, "CCCC") {
		t.Fatal("unverified deletion lost hidden remote edit")
	}
}

func TestRemotePollingDetectsChangedHashWithSameSizeAndTime(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	const key = "from-cloud.txt"
	stamp := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	writeVersion(t, task.RemoteRoot, key, "AAAA", stamp)
	item := state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}
	if err := eng.processEvent(ctx, task, item); err != nil {
		t.Fatal(err)
	}
	base, _, err := eng.Store.LoadBaseline(ctx, task.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := eng.Remote.Stat(ctx, task.RemoteRoot, key)
	if err != nil {
		t.Fatal(err)
	}
	listed := &listingSource{Remote: eng.Remote, files: []rclone.Entry{entry}}
	eng.Remote = listed
	var index remoteIndex
	if err := eng.reconcileRemote(ctx, task, &index); err != nil {
		t.Fatal(err)
	}
	if q, err := eng.Store.Queue(ctx, task.ID, 1); err != nil || len(q) != 0 {
		t.Fatal("unexpected unmodified file")
	}
	writeVersion(t, task.RemoteRoot, key, "BBBB", stamp)
	entry, err = eng.Remote.Stat(ctx, task.RemoteRoot, key)
	if err != nil {
		t.Fatal(err)
	}
	listed.files = []rclone.Entry{entry}
	if err := eng.reconcileRemote(ctx, task, &index); err != nil {
		t.Fatal(err)
	}
	q, err := eng.Store.Queue(ctx, task.ID, 1)
	if err != nil || len(q) != 1 || q[0].Path != key || base.Remote.ContentID == "" {
		t.Fatal("hash-only cloud change not queued")
	}
	if err := eng.processEvent(ctx, task, q[0]); err != nil {
		t.Fatal(err)
	}
	if !fileContains(filepath.Join(task.LocalRoot, key), "BBBB") {
		t.Fatal("did not apply remote content change")
	}
}

func TestHashDetectsSameSizeAndTimestampEdits(t *testing.T) {
	eng, task := integrationPair(t)
	const key = "same-size.txt"
	pending := state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}
	original := time.Date(2026, 12, 13, 3, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	left := writeVersion(t, task.LocalRoot, key, "AAAA", original)
	right := writeVersion(t, task.RemoteRoot, key, "AAAA", original)
	var actions []syncer.Action
	eng.OnTransfer = func(_ model.Task, _ string, a syncer.Action, done bool, err error) {
		if done && err == nil {
			actions = append(actions, a)
		}
	}
	check := func(want string, action syncer.Action) {
		t.Helper()
		actions = nil
		if err := eng.processEvent(t.Context(), task, pending); err != nil {
			t.Fatal(err)
		}
		base, ok, err := eng.Store.LoadBaseline(t.Context(), task.ID, key)
		if err != nil || !ok || base.Local.ContentID == "" || base.Remote.ContentID != base.Local.ContentID {
			t.Fatal("missing matching hashes in saved pair")
		}
		if !fileContains(left, want) || !fileContains(right, want) {
			t.Fatalf("did not converge to %q", want)
		}
		if action == syncer.ActionNoop && len(actions) != 0 || action != syncer.ActionNoop && (len(actions) != 1 || actions[0] != action) {
			t.Fatalf("unexpected actions %v for %s", actions, want)
		}
	}
	check("AAAA", syncer.ActionNoop)
	writeVersion(t, task.RemoteRoot, key, "BBBB", original)
	check("BBBB", syncer.ActionDownload)
	writeVersion(t, task.LocalRoot, key, "CCCC", original)
	check("CCCC", syncer.ActionUpload)
	for _, location := range []string{left, right} {
		for _, stamp := range []time.Time{original.Add(-24 * time.Hour), original.Add(24 * time.Hour), original} {
			if err := os.Chtimes(location, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			check("CCCC", syncer.ActionNoop)
		}
	}
	writeVersion(t, task.LocalRoot, key, "DDDD", original.Add(time.Second))
	writeVersion(t, task.RemoteRoot, key, "EEEE", original.Add(2*time.Second))
	check("EEEE", syncer.ActionDownload)
	if entries, err := filepath.Glob(filepath.Join(task.LocalRoot, "*.conflict-*")); err != nil || len(entries) != 0 {
		t.Fatal("unexpected extra copy")
	}
}

func TestOneSidedContentChangeSurvivesBackdatedTimestamp(t *testing.T) {
	eng, task := integrationPair(t)
	ctx := t.Context()
	original := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	older := original.Add(-5 * 24 * time.Hour)
	for _, tc := range []struct {
		name                    string
		stamp                   time.Time
		replace, cloud, offline bool
	}{
		{"local-backdated", older, false, false, false},
		{"local-replacement", older, true, false, false},
		{"remote-replacement", older, true, true, false},
		{"local-unchanged-stamp", original, true, false, false},
		{"offline-replacement-same-stamp", original, true, false, true},
		{"offline-rewrite-same-stamp", original, false, false, true},
		{"offline-backdated", older, true, false, true},
		{"offline-cloud-backdated", older, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := tc.name + ".txt"
			active := state.PendingEvent{Path: key, Kind: syncer.ChangeUpsert}
			left := writeVersion(t, task.LocalRoot, key, "AAAA", original)
			right := writeVersion(t, task.RemoteRoot, key, "AAAA", original)
			if err := eng.processEvent(ctx, task, active); err != nil {
				t.Fatal(err)
			}
			root, target := task.LocalRoot, left
			if tc.cloud {
				root, target = task.RemoteRoot, right
			}
			if tc.replace {
				staged := writeVersion(t, root, "incoming.tmp", "BBBB", tc.stamp)
				if err := os.Rename(staged, target); err != nil {
					t.Fatal(err)
				}
			} else {
				if tc.offline {
					time.Sleep(20 * time.Millisecond)
				}
				writeVersion(t, root, key, "BBBB", tc.stamp)
			}
			if tc.offline {
				if err := eng.reconcileLocal(ctx, task); err != nil {
					t.Fatal(err)
				}
				if err := eng.reconcileRemote(ctx, task, &remoteIndex{}); err != nil {
					t.Fatal(err)
				}
				q, err := eng.Store.Queue(ctx, task.ID, 100)
				if err != nil || len(q) != 1 || q[0].Path != key {
					t.Fatalf("recovery failed to isolate the changed file: %v %v", q, err)
				}
				active = q[0]
			}
			if err := eng.processEvent(ctx, task, active); err != nil {
				t.Fatal(err)
			}
			if !fileContains(left, "BBBB") || !fileContains(right, "BBBB") {
				t.Fatal("timestamp defeated the sole post-sync edit")
			}
			if err := eng.Store.Complete(ctx, task.ID, active); err != nil {
				t.Fatal(err)
			}
		})
	}
}
