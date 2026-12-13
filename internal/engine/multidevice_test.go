package engine

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/webdav"
	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

type device struct {
	engine    *Engine
	task      model.Task
	run       engineRun
	firstScan chan struct{}
	completed [5]atomic.Int32
	shared    string
}

func newDevice(t *testing.T, root, name string, seconds int, interval time.Duration) *device {
	t.Helper()
	return newConfiguredDevice(t, root, name, seconds, interval, "")
}

func newConfiguredDevice(t *testing.T, root, name string, seconds int, interval time.Duration, endpoint string) *device {
	t.Helper()
	binary, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone executable is not installed")
	}
	home := t.TempDir()
	task, err := model.NewTask(name, t.TempDir(), name+":")
	if err != nil {
		t.Fatal(err)
	}
	task.ConfigPath = filepath.Join(home, "rclone.conf")
	env := "RCLONE_CONFIG_" + strings.ToUpper(name)
	var environment []string
	if endpoint == "" {
		task.Provider = "alias"
		task.LocalRemote = root
		environment = []string{env + "_TYPE=alias", env + "_REMOTE=" + filepath.ToSlash(root)}
	} else {
		task.Provider = "webdav"
		environment = []string{env + "_TYPE=webdav", env + "_VENDOR=other", env + "_URL=" + endpoint + "/"}
	}
	if err := task.BindDirectories(); err != nil {
		t.Fatal(err)
	}
	task.RemotePollSeconds = seconds
	db, err := state.Open(filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.SaveTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	client, err := rclone.Start(t.Context(), rclone.Options{Binary: binary, ConfigPath: task.ConfigPath,
		Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	d := &device{engine: newTestEngine(db, client), task: task, shared: root}
	d.engine.PollInterval = interval
	d.engine.OnTransfer = func(_ model.Task, _ string, action syncer.Action, done bool, err error) {
		if done && err == nil {
			d.completed[action].Add(1)
		}
	}
	t.Cleanup(func() { d.stop(t) })
	return d
}

func (d *device) start(t *testing.T) {
	t.Helper()
	d.firstScan = make(chan struct{}, 1)
	d.engine.OnScan = func(model.Task) { signal(d.firstScan) }
	d.run = startEngine(t, d.engine)
	select {
	case <-d.firstScan:
	case <-time.After(12 * time.Second):
		t.Fatalf("device scan did not start: %v", d.run.lastError())
	}
}
func (d *device) stop(t *testing.T) {
	if d.run.cancel != nil {
		d.run.stop(t)
		d.run = engineRun{}
	}
}

func (d *device) counts() [5]int32 {
	var counts [5]int32
	for action := range d.completed {
		counts[action] = d.completed[action].Load()
	}
	return counts
}

func (d *device) synced(t *testing.T, ctx context.Context, key, content string) {
	t.Helper()
	waitFor(t, ctx, func() bool {
		actual := filepath.Join(d.task.LocalRoot, filepath.FromSlash(key))
		base, ok, err := d.engine.Store.LoadBaseline(ctx, d.task.ID, key)
		if err != nil {
			return false
		}
		if content == "" {
			if _, err := os.Stat(actual); ok || !errors.Is(err, os.ErrNotExist) {
				return false
			}
		} else {
			if !ok || !base.Local.Exists || !base.Remote.Exists || base.Diverged() || !fileContains(actual, content) || !fileContains(filepath.Join(d.shared, key), content) {
				return false
			}
			now, err := syncer.LocalSnapshotFor(ctx, actual, true, base.Local.ContentID)
			if err != nil || !syncer.ConfirmedVersion(now, base.Local) {
				return false
			}
		}
		// The completion callback runs after the baseline commit but before the event is acknowledged.
		queue, err := d.engine.Store.Queue(ctx, d.task.ID, 1)
		return err == nil && len(queue) == 0
	}, d.run.lastError)
}

func TestWebDAVMultipleDevices(t *testing.T) {
	root := t.TempDir()
	srv := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()})
	t.Cleanup(srv.Close)
	a := newConfiguredDevice(t, root, "webwin", 5, 150*time.Millisecond, srv.URL)
	b := newConfiguredDevice(t, root, "webmac", 5, 210*time.Millisecond, srv.URL)
	const key = "sample.txt"
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeVersion(t, root, key, "base", old)
	writeVersion(t, a.task.LocalRoot, key, "base", old)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	a.start(t)
	b.start(t)
	a.synced(t, ctx, key, "base")
	b.synced(t, ctx, key, "base")
	if a.counts() != [5]int32{} {
		t.Fatal("identical WebDAV file was rewritten")
	}
	writeVersion(t, a.task.LocalRoot, key, "from first", time.Now().Add(-time.Second))
	a.synced(t, ctx, key, "from first")
	b.synced(t, ctx, key, "from first")
	writeVersion(t, b.task.LocalRoot, key, "from second device", time.Now().Add(time.Second))
	b.synced(t, ctx, key, "from second device")
	a.synced(t, ctx, key, "from second device")
	if err := os.Remove(filepath.Join(a.task.LocalRoot, key)); err != nil {
		t.Fatal(err)
	}
	a.synced(t, ctx, key, "")
	b.synced(t, ctx, key, "")
	if _, err := os.Stat(filepath.Join(root, key)); !os.IsNotExist(err) {
		t.Fatal("file resurrected on WebDAV")
	}
}

func TestClientsExchangeThroughCloud(t *testing.T) {
	shared := t.TempDir()
	realtime := os.Getenv("SYNC_REAL_POLL") == "1"
	sender, receiver := 80*time.Millisecond, 180*time.Millisecond
	if realtime {
		sender, receiver = 0, 0
	}
	win := newDevice(t, shared, "winclient", 5, sender)
	mac := newDevice(t, shared, "macclient", 300, receiver)
	win.start(t)
	mac.start(t)
	const key = "Archives/语料：参考/报告？｜24ch.txt"
	when := time.Date(2026, 12, 13, 3, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	writeVersion(t, win.task.LocalRoot, key, "from Windows", when)
	win.synced(t, ctx, key, "from Windows")
	t.Logf("first upload after %s", time.Since(started).Round(time.Millisecond))
	if realtime {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(t.Context(), 330*time.Second)
		defer stop()
	}
	mac.synced(t, ctx, key, "from Windows")
	took := time.Since(started)
	t.Logf("receiver observed file after %s (real timer: %t)", took.Round(time.Millisecond), realtime)
	if realtime && (took < 295*time.Second || took > 315*time.Second) {
		t.Fatalf("poll ignored configured interval: %s", took)
	}
	info, err := os.Stat(filepath.Join(mac.task.LocalRoot, key))
	if err != nil || !info.ModTime().Equal(when) {
		t.Fatal("modification time not preserved on receiver")
	}
	writeVersion(t, mac.task.LocalRoot, key, "from macOS", when.Add(time.Hour))
	mac.synced(t, ctx, key, "from macOS")
	win.synced(t, ctx, key, "from macOS")
	if !fileContains(filepath.Join(shared, key), "from macOS") {
		t.Fatal("missing latest cloud version")
	}
	if realtime {
		return
	}

	if err := os.Remove(filepath.Join(mac.task.LocalRoot, key)); err != nil {
		t.Fatal(err)
	}
	mac.synced(t, ctx, key, "")
	win.synced(t, ctx, key, "")
	if _, err := os.Stat(filepath.Join(shared, key)); !os.IsNotExist(err) {
		t.Fatal("remote deletion was undone")
	}
	writeVersion(t, mac.task.LocalRoot, key, "recreated", when.Add(2*time.Hour))
	mac.synced(t, ctx, key, "recreated")
	win.synced(t, ctx, key, "recreated")
	mac.stop(t)
	writeVersion(t, win.task.LocalRoot, key, "older update", when.Add(3*time.Hour))
	win.synced(t, ctx, key, "older update")
	writeVersion(t, mac.task.LocalRoot, key, "newer offline update", when.Add(4*time.Hour))
	mac.start(t)
	mac.synced(t, ctx, key, "newer offline update")
	win.synced(t, ctx, key, "newer offline update")
	if err := os.Remove(filepath.Join(win.task.LocalRoot, key)); err != nil {
		t.Fatal(err)
	}
	win.synced(t, ctx, key, "")
	mac.synced(t, ctx, key, "")
	for _, d := range []*device{win, mac} {
		select {
		case <-d.firstScan:
		default:
		}
		for i := 0; i < 2; i++ {
			select {
			case <-d.firstScan:
			case <-ctx.Done():
				t.Fatalf("no follow-up scan on %s", d.task.Name)
			}
		}
		d.synced(t, ctx, key, "")
	}
	wantWin := [5]int32{syncer.ActionUpload: 2, syncer.ActionDownload: 3, syncer.ActionDeleteLocal: 1, syncer.ActionDeleteRemote: 1}
	wantMac := [5]int32{syncer.ActionUpload: 3, syncer.ActionDownload: 1, syncer.ActionDeleteLocal: 1, syncer.ActionDeleteRemote: 1}
	if win.counts() != wantWin || mac.counts() != wantMac {
		t.Fatalf("unexpected transfers after two fresh scans per client: win %v (want %v), mac %v (want %v)", win.counts(), wantWin, mac.counts(), wantMac)
	}
	for _, root := range []string{shared, win.task.LocalRoot, mac.task.LocalRoot} {
		entries, err := os.ReadDir(filepath.Join(root, filepath.Dir(key)))
		if err != nil || len(entries) != 0 {
			t.Fatalf("unexpected files after deletion: %v %v", entries, err)
		}
	}
}
