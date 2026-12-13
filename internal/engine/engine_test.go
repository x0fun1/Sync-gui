package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rclone-gui/internal/config"
	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

func TestBidirectionalSyncAndRestartRecovery(t *testing.T) {
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone executable is not installed")
	}
	workspace := t.TempDir()
	localRoot := filepath.Join(workspace, "local")
	remoteRoot := filepath.Join(workspace, "remote")
	if err := os.MkdirAll(filepath.Join(localRoot, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(remoteRoot, "cloud"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localRoot, "nested", "upload.txt"), []byte("local seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remoteRoot, "cloud", "download.txt"), []byte("remote seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	task, err := model.NewTask("Integration", localRoot, remoteRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(workspace, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	rcloneClient, err := rclone.Start(context.Background(), rclone.Options{
		Binary:     binary,
		ConfigPath: filepath.Join(workspace, "rclone.conf"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rcloneClient.Close()

	engine := newTestEngine(store, rcloneClient)
	localChanges := make(chan syncer.Change, 32)
	engine.OnChange = func(_ model.Task, change syncer.Change) {
		select {
		case localChanges <- change:
		default:
		}
	}
	runEngine := startEngine(t, engine)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	waitFor(t, ctx, func() bool {
		return fileContains(filepath.Join(remoteRoot, "nested", "upload.txt"), "local seed") &&
			fileContains(filepath.Join(localRoot, "cloud", "download.txt"), "remote seed") &&
			hasSuccessfulTaskResult(store, task.ID)
	}, runEngine.lastError)
	drainChanges(localChanges)

	localUpload := filepath.Join(localRoot, "nested", "upload.txt")
	if err := os.WriteFile(localUpload, []byte("local updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForChange(t, ctx, localChanges, "nested/upload.txt", syncer.ChangeUpsert, runEngine.lastError)
	waitFor(t, ctx, func() bool {
		return fileContains(filepath.Join(remoteRoot, "nested", "upload.txt"), "local updated")
	}, runEngine.lastError)

	remoteDownload := filepath.Join(remoteRoot, "cloud", "download.txt")
	if err := os.WriteFile(remoteDownload, []byte("remote updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, func() bool {
		return fileContains(filepath.Join(localRoot, "cloud", "download.txt"), "remote updated")
	}, runEngine.lastError)

	if err := os.Remove(localUpload); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, func() bool {
		_, err := os.Stat(filepath.Join(remoteRoot, "nested", "upload.txt"))
		return errors.Is(err, os.ErrNotExist)
	}, runEngine.lastError)

	if err := os.Remove(remoteDownload); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, func() bool {
		_, err := os.Stat(filepath.Join(localRoot, "cloud", "download.txt"))
		return errors.Is(err, os.ErrNotExist)
	}, runEngine.lastError)

	runEngine.stop(t)
	if err := os.WriteFile(filepath.Join(remoteRoot, "offline", "recovered.txt"), []byte("after restart"), 0o600); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(remoteRoot, "offline"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remoteRoot, "offline", "recovered.txt"), []byte("after restart"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	restarted := startEngine(t, newTestEngine(store, rcloneClient))
	defer restarted.stop(t)
	restartCtx, cancelRestart := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRestart()
	waitFor(t, restartCtx, func() bool {
		return fileContains(filepath.Join(localRoot, "offline", "recovered.txt"), "after restart")
	}, restarted.lastError)
}

func drainChanges(changes <-chan syncer.Change) {
	for {
		select {
		case <-changes:
		default:
			return
		}
	}
}

func waitForChange(t *testing.T, ctx context.Context, changes <-chan syncer.Change, expectedPath string, expectedKind syncer.ChangeKind, lastError func() error) {
	t.Helper()
	observed := make([]syncer.Change, 0)
	for {
		select {
		case change := <-changes:
			observed = append(observed, change)
			if change.Path == expectedPath && change.Kind == expectedKind {
				return
			}
		case <-ctx.Done():
			t.Fatalf("local event %q was not reported: %v; observed %v; diagnostic %v", expectedPath, ctx.Err(), observed, lastError())
		}
	}
}

func integrationPair(t *testing.T) (*Engine, model.Task) {
	t.Helper()
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone executable is not installed")
	}
	local, remote, root := t.TempDir(), t.TempDir(), t.TempDir()
	task, err := model.NewTask("Archives", local, remote)
	if err != nil {
		t.Fatal(err)
	}
	task.LocalRemote = remote
	store, err := state.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.SaveTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	client, err := rclone.Start(t.Context(), rclone.Options{Binary: binary, ConfigPath: filepath.Join(root, "rclone.conf")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return newTestEngine(store, client), task
}

func writeVersion(t *testing.T, root, relative, contents string, modified time.Time) string {
	t.Helper()
	location := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(location), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(location, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(location, modified, modified); err != nil {
		t.Fatal(err)
	}
	return location
}

func TestNewestFileWinsWithoutExtraCopies(t *testing.T) {
	eng, task := integrationPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const corpus = "linguistic corpus material/government report/cooked/re_ch/24ch.txt"
	old := time.Date(2024, 11, 5, 5, 0, 0, 0, time.UTC)
	recent := old.Add(2 * time.Minute)
	wants := map[string]string{}
	for _, tc := range []struct {
		key, local, remote    string
		localTime, remoteTime time.Time
		want                  string
	}{
		{corpus, "local", "cloud", old, recent, "cloud"},
		{"local.txt", "local", "cloud", recent, old, "local"},
		{"same.txt", "local", "cloud", recent, recent, "local"},
		{"same-content.txt", "shared", "shared", old, recent, "shared"},
		{"old-baseline.txt", "local", "cloud", old, recent, "cloud"},
		{"unrelated.conflict-topic.txt", "local", "cloud", recent, old, "local"},
	} {
		left := writeVersion(t, task.LocalRoot, tc.key, tc.local, tc.localTime)
		writeVersion(t, task.RemoteRoot, tc.key, tc.remote, tc.remoteTime)
		if tc.key == "old-baseline.txt" {
			local, err := syncer.LocalSnapshot(ctx, left, true)
			if err != nil {
				t.Fatal(err)
			}
			remote, err := eng.remoteSnapshot(ctx, task, tc.key)
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Store.SaveBaseline(ctx, task.ID, tc.key, syncer.Baseline{Local: local, Remote: remote}); err != nil {
				t.Fatal(err)
			}
		}
		wants[tc.key] = tc.want
	}
	legacy := "linguistic corpus material/government report/cooked/re_ch/24ch.conflict-3d984e52.txt"
	legacyFile := writeVersion(t, task.LocalRoot, legacy, "previous copy", old)
	if err := eng.Store.Enqueue(ctx, task.ID, syncer.Change{Path: legacy, Kind: syncer.ChangeUpsert}); err != nil {
		t.Fatal(err)
	}
	var changesMu sync.Mutex
	transfers := make(map[string]int)
	eng.OnTransfer = func(_ model.Task, key string, _ syncer.Action, done bool, err error) {
		if done && err == nil {
			changesMu.Lock()
			transfers[key]++
			changesMu.Unlock()
		}
	}
	for run := 0; run < 2; run++ {
		runner := startEngine(t, eng)
		waitFor(t, ctx, func() bool {
			for key, want := range wants {
				if !fileContains(filepath.Join(task.LocalRoot, key), want) || !fileContains(filepath.Join(task.RemoteRoot, key), want) {
					return false
				}
				base, ok, err := eng.Store.LoadBaseline(ctx, task.ID, key)
				if err != nil || !ok || base.Diverged() || base.Local.ContentID == "" || base.Remote.ContentID != base.Local.ContentID {
					return false
				}
			}
			q, err := eng.Store.Queue(ctx, task.ID, 100)
			return err == nil && len(q) == 0
		}, runner.lastError)
		time.Sleep(250 * time.Millisecond)
		runner.stop(t)
	}
	if !fileContains(legacyFile, "previous copy") {
		t.Fatal("lost a historical copy")
	}
	for _, root := range []string{task.LocalRoot, task.RemoteRoot} {
		err := filepath.WalkDir(root, func(location string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			relative, err := filepath.Rel(root, location)
			if _, ok := wants[filepath.ToSlash(relative)]; !ok && location != legacyFile {
				t.Errorf("unexpected copy: %s", relative)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	changesMu.Lock()
	defer changesMu.Unlock()
	for key := range wants {
		want := 1
		if key == "same-content.txt" {
			want = 0
		}
		if transfers[key] != want {
			t.Errorf("%q transfers=%d, want %d", key, transfers[key], want)
		}
	}
	if transfers[legacy] != 0 {
		t.Fatal("old generated copy was uploaded")
	}
}

func newTestEngine(store *state.Store, client *rclone.Client) *Engine {
	settings := config.DefaultSettings()
	settings.MaxParallelTasks = 2
	settings.TransfersPerTask = 2
	return &Engine{
		Store:          store,
		Remote:         client,
		Settings:       settings,
		PollInterval:   50 * time.Millisecond,
		StableInterval: 10 * time.Millisecond,
	}
}

type engineRun struct {
	cancel    context.CancelFunc
	done      <-chan error
	lastError func() error
}

func startEngine(t *testing.T, engine *Engine) engineRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var errorMu sync.Mutex
	var lastError error
	engine.OnError = func(_ model.Task, operation string, err error) {
		if errors.Is(err, context.Canceled) {
			return
		}
		errorMu.Lock()
		lastError = fmt.Errorf("%s: %w", operation, err)
		errorMu.Unlock()
	}
	go func() {
		done <- engine.Run(ctx)
	}()
	return engineRun{
		cancel: cancel,
		done:   done,
		lastError: func() error {
			errorMu.Lock()
			currentError := lastError
			errorMu.Unlock()
			if currentError != nil {
				return currentError
			}
			tasks, _ := engine.Store.Tasks(context.Background())
			if len(tasks) == 0 {
				return nil
			}
			pending, _ := engine.Store.Pending(context.Background(), tasks[0].ID, 20, time.Now())
			baselines, _ := engine.Store.Baselines(context.Background(), tasks[0].ID)
			return fmt.Errorf("diagnostic pending=%#v baselines=%#v", pending, baselines)
		},
	}
}

func (run engineRun) stop(t *testing.T) {
	t.Helper()
	run.cancel()
	select {
	case err := <-run.done:
		if err != nil {
			t.Errorf("engine stopped with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("engine did not stop after cancellation")
	}
}

func waitFor(t *testing.T, ctx context.Context, condition func() bool, lastError func() error) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-ctx.Done():
			if lastError != nil && lastError() != nil {
				t.Fatalf("condition was not reached: %v; last engine error: %v", ctx.Err(), lastError())
			}
			t.Fatalf("condition was not reached: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

func fileContains(filePath, expected string) bool {
	contents, err := os.ReadFile(filePath)
	return err == nil && strings.TrimSpace(string(contents)) == expected
}

func hasSuccessfulTaskResult(store *state.Store, taskID string) bool {
	tasks, err := store.Tasks(context.Background())
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if task.ID == taskID {
			return !task.LastSuccessfulSyncAt.IsZero()
		}
	}
	return false
}
