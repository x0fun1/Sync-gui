package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"rclone-gui/internal/config"
	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
	"rclone-gui/internal/watch"
)

const (
	snapshotBatchSize = 256
	claimLease        = 30 * time.Minute
)

var ErrChangedDuringTransfer = errors.New("文件仍在变化，稍后重新核对")
var errAwaitingScan = errors.New("文件状态与云端列表不一致，等待再次核对")
var errAwaitingDelete = errors.New("等待云端确认删除")

type directoryCheck struct {
	once sync.Once
	err  error
}

type Remote interface {
	List(context.Context, string, bool, func(rclone.Entry) error) error
	Stat(context.Context, string, string) (rclone.Entry, error)
	CopyFile(context.Context, string, string, string, string) error
	CreateFile(context.Context, string, string, string, string) error
	HashFile(context.Context, string, string, string) (string, error)
	DeleteFile(context.Context, string, string) error
	Mkdir(context.Context, string, string) error
}

type Engine struct {
	Store          *state.Store
	Remote         Remote
	Settings       config.Settings
	PollInterval   time.Duration
	StableInterval time.Duration
	OnError        func(model.Task, string, error)
	OnChange       func(model.Task, syncer.Change)
	OnTransfer     func(model.Task, string, syncer.Action, bool, error)
	OnQueue        func()
	OnComplete     func(model.Task, string)
	OnScan         func(model.Task)
	OnLocalReady   func(model.Task)
	scans          sync.Map
}

func (engine *Engine) Run(ctx context.Context) error {
	if engine.Store == nil {
		return errors.New("state store is required")
	}
	if engine.Remote == nil {
		return errors.New("rclone remote is required")
	}
	if err := engine.Settings.Validate(); err != nil {
		return err
	}
	tasks, err := engine.Store.Tasks(ctx)
	if err != nil {
		return err
	}

	slots := make(chan struct{}, engine.Settings.MaxParallelTasks)
	var tasksDone sync.WaitGroup
	for _, task := range tasks {
		if !task.Enabled {
			continue
		}
		tasksDone.Add(1)
		go func() {
			defer tasksDone.Done()
			engine.RunTask(ctx, task, slots)
		}()
	}
	<-ctx.Done()
	tasksDone.Wait()
	return nil
}

func (engine *Engine) RunTask(ctx context.Context, task model.Task, slots chan struct{}) {
	engine.scans.Delete(task.ID)
	defer engine.scans.Delete(task.ID)
	workSignal := make(chan struct{}, 1)
	changes := make(chan syncer.Change, 1024)
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Go(func() { engine.watchLocal(ctx, task, changes, workSignal) })
	workers.Go(func() { engine.collectChanges(ctx, task, changes, workSignal) })
	workers.Go(func() { engine.runQueue(ctx, task, slots, workSignal) })
	defer func() {
		cancel()
		workers.Wait()
	}()

	// Start the first check directly, independently of local recovery and
	// transfer slots. Only subsequent checks wait for the polling interval.
	engine.pollRemote(ctx, task, workSignal)
}

func (engine *Engine) runQueue(ctx context.Context, task model.Task, slots chan struct{}, workSignal chan struct{}) {
	for ctx.Err() == nil {
		next, found, err := engine.Store.NextWork(ctx, task.ID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			engine.reportError(task, "读取队列", err)
			if !waitContext(ctx, time.Second) {
				return
			}
			continue
		}
		if found && !next.After(time.Now()) {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			engine.processTaskQueue(ctx, task, workSignal)
			<-slots
			continue
		}
		var retry <-chan time.Time
		if found {
			retry = time.After(time.Until(next))
		}
		select {
		case <-ctx.Done():
			return
		case <-workSignal:
		case <-retry:
		}
	}
}

func (engine *Engine) collectChanges(ctx context.Context, task model.Task, changes <-chan syncer.Change, workSignal chan<- struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case first := <-changes:
			batch := []syncer.Change{first}
			timer := time.NewTimer(80 * time.Millisecond)
		collect:
			for len(batch) < snapshotBatchSize {
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case change := <-changes:
					batch = append(batch, change)
				case <-timer.C:
					break collect
				}
			}
			timer.Stop()
			var files []syncer.Change
			for _, change := range syncer.Coalesce(batch) {
				if syncer.IsInternalPath(change.Path) {
					continue
				}
				if engine.OnChange != nil {
					engine.OnChange(task, change)
				}
				if !change.IsDir && change.Path != "." {
					files = append(files, change)
					continue
				}
				if err := engine.handleLocalChange(ctx, task, change); err != nil && !errors.Is(err, os.ErrNotExist) {
					engine.reportError(task, "处理本地变更", err)
				}
			}
			if len(files) > 0 {
				if err := engine.Store.EnqueueBatch(ctx, task.ID, files); err != nil {
					engine.reportError(task, "记录本地变更", err)
				}
			}
			signal(workSignal)
		}
	}
}

func (engine *Engine) watchLocal(ctx context.Context, task model.Task, changes chan<- syncer.Change, workSignal chan<- struct{}) {
	for ctx.Err() == nil {
		localWatcher, err := watch.NewLocal(task.LocalRoot, changes)
		if err != nil {
			engine.reportError(task, "启动本地监听", err)
			if !waitContext(ctx, time.Second) {
				return
			}
			continue
		}
		watchDone := make(chan error, 1)
		go func() {
			watchDone <- localWatcher.Run(ctx)
		}()
		for failures := 0; ; failures++ {
			if err := engine.reconcileLocal(ctx, task); err != nil {
				engine.reportError(task, "本地恢复扫描", err)
				if !waitContext(ctx, retryDelay(failures)) {
					<-watchDone
					return
				}
				continue
			}
			if engine.OnLocalReady != nil {
				engine.OnLocalReady(task)
			}
			signal(workSignal)
			break
		}

		select {
		case <-ctx.Done():
			<-watchDone
			return
		case err := <-watchDone:
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				engine.reportError(task, "本地监听中断", err)
			}
		}
		if !waitContext(ctx, time.Second) {
			return
		}
	}
}

func (engine *Engine) pollRemote(ctx context.Context, task model.Task, workSignal chan<- struct{}) {
	interval := engine.PollInterval
	if interval <= 0 {
		interval = time.Duration(task.RemotePollSeconds) * time.Second
	}
	var index remoteIndex
	for ctx.Err() == nil {
		started := time.Now()
		if err := engine.reconcileRemote(ctx, task, &index); err != nil {
			if ctx.Err() == nil {
				engine.reportError(task, "远端变更扫描", err)
			}
		} else {
			if engine.OnScan != nil {
				engine.OnScan(task)
			}
			signal(workSignal)
		}
		delay := interval - time.Since(started)
		if delay < interval/10 {
			delay = interval / 10
		}
		if !waitContext(ctx, delay) {
			return
		}
	}
}

func (engine *Engine) handleLocalChange(ctx context.Context, task model.Task, change syncer.Change) error {
	if syncer.IsInternalPath(change.Path) {
		return nil
	}
	if change.Path == "." {
		return engine.reconcileLocal(ctx, task)
	}
	if change.IsDir {
		if change.Kind == syncer.ChangeDelete {
			return engine.Store.EnqueueSubtreeDelete(ctx, task.ID, change.Path)
		}
		if err := engine.enqueueLocalSubtree(ctx, task, change.Path); err != nil {
			return err
		}
		return engine.Store.EnqueueSubtreeDelete(ctx, task.ID, change.Path)
	}
	return engine.Store.Enqueue(ctx, task.ID, change)
}

func (engine *Engine) reconcileLocal(ctx context.Context, task model.Task) error {
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	revision, err := engine.Store.BaselineRevision(task.ID)
	if err != nil {
		return err
	}
	epoch, err := engine.Store.NextLocalEpoch(ctx, task.ID)
	if err != nil {
		return err
	}
	batch := make([]state.RemoteEntry, 0, snapshotBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := engine.Store.RecordLocalBatch(ctx, task.ID, epoch, batch, revision); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	err = filepath.WalkDir(task.LocalRoot, func(current string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if current != task.LocalRoot && errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if current == task.LocalRoot {
			return nil
		}
		if syncer.IsInternalPath(entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relativePath, err := filepath.Rel(task.LocalRoot, current)
		if err != nil {
			return err
		}
		snapshot := syncer.LocalMetadata(current, info)
		batch = append(batch, state.RemoteEntry{Path: filepath.ToSlash(relativePath), Snapshot: snapshot})
		if len(batch) >= snapshotBatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	return engine.Store.QueueLocalChanges(ctx, task.ID, epoch)
}

func (engine *Engine) enqueueLocalSubtree(ctx context.Context, task model.Task, relativeRoot string) error {
	cleanRoot, err := syncer.NormalizeRelativePath(relativeRoot)
	if err != nil {
		return err
	}
	fullRoot, err := syncer.LocalPath(task.LocalRoot, cleanRoot)
	if err != nil {
		return err
	}
	batch := make([]syncer.Change, 0, snapshotBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := engine.Store.EnqueueBatch(ctx, task.ID, batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	err = filepath.WalkDir(fullRoot, func(current string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if syncer.IsInternalPath(entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relativePath, err := filepath.Rel(task.LocalRoot, current)
		if err != nil {
			return err
		}
		batch = append(batch, syncer.Change{Path: filepath.ToSlash(relativePath), Kind: syncer.ChangeUpsert})
		if len(batch) >= snapshotBatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

type remoteBatch struct {
	digest [sha256.Size]byte
	epoch  uint64
}

type remoteIndex struct {
	batches  []remoteBatch
	revision uint64
	complete bool
}

func (engine *Engine) reconcileRemote(ctx context.Context, task model.Task, index *remoteIndex) (result error) {
	defer func() {
		if result != nil {
			engine.scans.Delete(task.ID)
		} else {
			engine.scans.Store(task.ID, &directoryCheck{})
			engine.Store.ScanFinished(task.ID)
		}
	}()
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	revision, err := engine.Store.BaselineRevision(task.ID)
	if err != nil {
		return err
	}
	deleted, err := engine.Store.RecentDeletions(ctx, task.ID, revision)
	if err != nil {
		return err
	}
	refreshBatch := false
	previous := *index
	*index = remoteIndex{}
	current := remoteIndex{revision: revision, complete: true}
	changed := !previous.complete || revision != previous.revision
	batch := make([]state.RemoteEntry, 0, snapshotBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		raw, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(raw)
		position := len(current.batches)
		if !refreshBatch && position < len(previous.batches) && previous.batches[position].digest == digest {
			current.batches = append(current.batches, previous.batches[position])
		} else {
			changed = true
			epoch, err := engine.Store.NextRemoteEpoch(ctx, task.ID)
			if err != nil {
				return err
			}
			if err := engine.Store.RecordRemoteBatch(ctx, task.ID, epoch, batch, revision); err != nil {
				return err
			}
			current.batches = append(current.batches, remoteBatch{digest: digest, epoch: epoch})
		}
		refreshBatch = false
		batch = batch[:0]
		return nil
	}
	err = engine.Remote.List(ctx, task.RemoteRoot, true, func(entry rclone.Entry) error {
		if entry.IsDir {
			return nil
		}
		cleanPath, err := syncer.NormalizeRelativePath(entry.Path)
		if err != nil || cleanPath == "." || entry.Path != cleanPath {
			if err == nil {
				err = errors.New("remote listing returned an ambiguous file path")
			}
			return fmt.Errorf("invalid remote file path %q: %w", entry.Path, err)
		}
		if syncer.IsInternalPath(cleanPath) {
			return nil
		}
		if _, ok := deleted[cleanPath]; ok {
			// An old listing can outlive a successful delete. Revalidate just
			// the listed path, including identical-metadata recreations.
			fresh, err := engine.Remote.Stat(ctx, task.RemoteRoot, cleanPath)
			if errors.Is(err, rclone.ErrRemoteNotFound) {
				delete(deleted, cleanPath) // keep its guard for another poll
				return nil
			}
			if err != nil {
				return err
			}
			if fresh.IsDir {
				return fmt.Errorf("远端路径 %q 已变为目录", cleanPath)
			}
			entry = fresh
			refreshBatch = true
		}
		batch = append(batch, state.RemoteEntry{
			Path: cleanPath,
			Snapshot: syncer.RemoteSnapshot(
				entry.Size,
				syncer.ModTimeNS(entry.ModTime),
				entry.ID,
				entry.Hashes,
			),
		})
		if len(batch) >= snapshotBatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if changed || len(current.batches) != len(previous.batches) {
		epochs := make(map[uint64]bool, len(current.batches))
		for _, stamp := range current.batches {
			epochs[stamp.epoch] = true
		}
		if err := engine.Store.QueueRemoteBatches(ctx, task.ID, epochs); err != nil {
			return err
		}
	}
	if err := engine.Store.RetireDeletions(ctx, task.ID, deleted); err != nil {
		return err
	}
	*index = current
	return nil
}

func (engine *Engine) processTaskQueue(ctx context.Context, task model.Task, workSignal chan<- struct{}) {
	workerCount := engine.Settings.TransfersPerTask
	// Workers join before the next batch. Even a long transfer must keep its path for this batch.
	batchTime := time.Now()
	var workers sync.WaitGroup
	var successful atomic.Int64
	var claimed atomic.Int64
	var failed atomic.Bool
	workers.Add(workerCount)
	for workerIndex := 0; workerIndex < workerCount; workerIndex++ {
		go func() {
			defer workers.Done()
			for ctx.Err() == nil && claimed.Add(1) <= snapshotBatchSize {
				items, err := engine.Store.ClaimPending(ctx, task.ID, 1, batchTime, claimLease)
				if err != nil {
					if ctx.Err() == nil {
						engine.reportError(task, "领取待处理任务", err)
					}
					return
				}
				if len(items) == 0 {
					return
				}
				item := items[0]
				scan := engine.Store.ScanNumber(task.ID)
				if err := engine.processEvent(ctx, task, item); err != nil {
					if ctx.Err() != nil {
						_ = engine.Store.ReleasePending(context.Background(), task.ID, item)
						return
					}
					if errors.Is(err, errAwaitingScan) || errors.Is(err, errAwaitingDelete) {
						// A list disagreement needs another scheduled poll, not
						// repeated stats. A pending delete needs only a point check.
						nextScan, delay := scan+1, time.Duration(0)
						if errors.Is(err, errAwaitingDelete) {
							nextScan, delay = 0, min(retryDelay(item.Checks+1), time.Minute)
						}
						if waitErr := engine.Store.WaitForConfirmation(ctx, task.ID, item, nextScan, delay); waitErr != nil {
							failed.Store(true)
							engine.reportError(task, "保存确认状态", waitErr)
						}
						signal(workSignal)
						continue
					}
					failed.Store(true)
					delay := retryDelay(item.Attempts)
					transient := errors.Is(err, ErrChangedDuringTransfer) || errors.Is(err, syncer.ErrSnapshotChanged)
					if transient && delay > 5*time.Second {
						delay = 5 * time.Second
					}
					if retryErr := engine.Store.RetryPending(ctx, task.ID, item, err, delay); retryErr != nil {
						engine.reportError(task, "保存重试状态", retryErr)
					}
					if !transient || item.Attempts >= 3 {
						engine.reportError(task, item.Path, err)
					}
				} else if err := engine.Store.Complete(ctx, task.ID, item); err != nil {
					if ctx.Err() != nil {
						_ = engine.Store.ReleasePending(context.Background(), task.ID, item)
						return
					}
					failed.Store(true)
					engine.reportError(task, "完成待处理任务", err)
				} else {
					successful.Add(1)
					if engine.OnComplete != nil {
						engine.OnComplete(task, item.Path)
					}
				}
				signal(workSignal)
			}
		}()
	}
	workers.Wait()
	if successful.Load() > 0 && !failed.Load() {
		if err := engine.Store.RecordTaskSuccess(ctx, task.ID, time.Now().UTC()); err != nil && ctx.Err() == nil {
			engine.reportError(task, "保存同步状态", err)
		}
	}
	if engine.OnQueue != nil {
		engine.OnQueue()
	}
}

func (engine *Engine) processEvent(ctx context.Context, task model.Task, item state.PendingEvent) (result error) {
	if syncer.IsInternalPath(item.Path) {
		return nil
	}
	if item.Path == "." {
		return engine.reconcileLocal(ctx, task)
	}
	if item.IsDir {
		return errors.New("directory event was not expanded into file paths")
	}
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	localPath, err := syncer.LocalPath(task.LocalRoot, item.Path)
	if err != nil {
		return err
	}
	if _, err := syncer.RclonePath(item.Path); err != nil {
		// A name which could never be addressed on the cloud was renamed
		// or removed locally. Retire the stale queue item without looking
		// up a different object or propagating a deletion.
		if _, statErr := os.Lstat(localPath); errors.Is(statErr, os.ErrNotExist) {
			if _, paired, dbErr := engine.Store.LoadBaseline(ctx, task.ID, item.Path); dbErr != nil {
				return dbErr
			} else if !paired {
				return nil
			}
		}
		return err
	}
	if task.LocalRemote != "" {
		if _, err := syncer.LocalPath(task.LocalRemote, item.Path); err != nil {
			return err
		}
	}
	if engine.StableInterval > 0 {
		if info, err := os.Lstat(localPath); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) < 2*engine.StableInterval {
			if _, err := syncer.WaitForStableFile(ctx, localPath, engine.StableInterval, 2); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return ErrChangedDuringTransfer
				}
				return err
			}
		}
	}
	remote, err := engine.remoteSnapshot(ctx, task, item.Path)
	if err != nil {
		return err
	}
	baseline, _, err := engine.Store.LoadBaseline(ctx, task.ID, item.Path)
	if err != nil {
		return err
	}
	if !remote.Exists {
		checkList := engine.Store.RemoteListed
		if baseline.Remote.Exists {
			checkList = engine.Store.RemoteAbsenceUnconfirmed
		}
		listed, err := checkList(ctx, task.ID, item.Path)
		if err != nil {
			return err
		}
		// A prior successful DeleteFile plus this per-file stat is sufficient
		// to finish our own operation. It never authorizes deleting a local file.
		if baseline.RemoteDeletePending {
			if _, e := os.Lstat(localPath); errors.Is(e, os.ErrNotExist) {
				return engine.Store.ConfirmDeletion(ctx, task, item, syncer.ActionDeleteRemote)
			} else if e != nil {
				return e
			}
			// A local recreation must go through the new-file path.
			if err := engine.Store.SaveTransfer(ctx, task, item.Path, syncer.Baseline{}, syncer.ActionDeleteRemote); err != nil {
				return err
			}
			baseline = syncer.Baseline{}
			listed = false
		}
		if listed && !baseline.Remote.Exists && !baseline.Local.Exists {
			// Stale 1.0.2 queue entries can survive a previously recorded
			// deletion. Both sides are absent, so no destructive work is due.
			if _, e := os.Lstat(localPath); errors.Is(e, os.ErrNotExist) {
				return engine.Store.ConfirmDeletion(ctx, task, item, syncer.ActionNoop)
			}
		}
		if _, ready := engine.scans.Load(task.ID); listed || (baseline.Remote.Exists && !ready) {
			return errAwaitingScan
		}
	}
	reference := remote.ContentID
	if reference == "" {
		reference = baseline.Local.ContentID
	}
	local, err := syncer.LocalSnapshotFor(ctx, localPath, true, reference)
	if err != nil {
		if errors.Is(err, syncer.ErrSnapshotChanged) || errors.Is(err, os.ErrNotExist) {
			return ErrChangedDuringTransfer
		}
		return err
	}
	if baseline.RemoteDeletePending && remote.Exists {
		// A request already accepted by the provider must not be replayed.
		// Recheck metadata only while the old object is still visible. A
		// different object at the same path is a new file, even with equal bytes.
		if baseline.SameRemoteObject(remote) {
			return errAwaitingDelete
		}
		baseline = syncer.Baseline{}
	}
	decision := syncer.Resolve(baseline, local, remote)
	if reference := syncer.HashReference(baseline, local, remote, decision.Action); reference != "" {
		content, err := engine.Remote.HashFile(ctx, task.RemoteRoot, item.Path, reference)
		if err != nil {
			return err
		}
		current, err := engine.remoteSnapshot(ctx, task, item.Path)
		if err != nil {
			return err
		}
		if !syncer.SameVersion(current, remote) {
			return ErrChangedDuringTransfer
		}
		verified := remote
		verified.ContentID = content
		decision = syncer.Resolve(baseline, local, verified)
	}
	if decision.Action != syncer.ActionNoop && engine.OnTransfer != nil {
		engine.OnTransfer(task, item.Path, decision.Action, false, nil)
		defer func() { engine.OnTransfer(task, item.Path, decision.Action, true, result) }()
	}
	switch decision.Action {
	case syncer.ActionNoop:
		if decision.Baseline != baseline {
			return engine.Store.SaveBaseline(ctx, task.ID, item.Path, decision.Baseline)
		}
		return nil
	case syncer.ActionUpload:
		return engine.upload(ctx, task, item.Path, localPath, local, remote)
	case syncer.ActionDownload:
		localAfter, err := engine.download(ctx, task, item.Path, local, remote)
		if err != nil {
			return err
		}
		return engine.Store.SaveTransfer(ctx, task, item.Path, syncer.Baseline{Local: localAfter, Remote: remote}, decision.Action)
	case syncer.ActionDeleteRemote:
		if local.Exists {
			return ErrChangedDuringTransfer
		}
		if engine.StableInterval > 0 && !waitContext(ctx, 2*engine.StableInterval) {
			return ctx.Err()
		}
		currentRemote, err := engine.remoteSnapshot(ctx, task, item.Path)
		if err != nil {
			return err
		}
		if !syncer.ConfirmedVersion(currentRemote, remote) {
			return ErrChangedDuringTransfer
		}
		if err := task.CheckDirectories(); err != nil {
			return err
		}
		if _, err := syncer.LocalPath(task.LocalRoot, item.Path); err != nil {
			return err
		}
		if _, err := os.Lstat(localPath); !errors.Is(err, os.ErrNotExist) {
			return ErrChangedDuringTransfer
		}
		deleteErr := engine.Remote.DeleteFile(ctx, task.RemoteRoot, item.Path)
		if deleteErr != nil && !errors.Is(deleteErr, rclone.ErrRemoteNotFound) {
			return deleteErr
		}
		// Once the backend accepted the delete, keep evidence of it even if
		// the task is paused while checking the result. A later scan must
		// still confirm absence before recording success.
		after, err := engine.remoteSnapshot(ctx, task, item.Path)
		if err != nil || after.Exists {
			baseline.RemoteDeletePending = true
			baseline.Remote = currentRemote
			if saveErr := engine.Store.SaveBaseline(context.WithoutCancel(ctx), task.ID, item.Path, baseline); saveErr != nil {
				return saveErr
			}
			if err == nil {
				return errAwaitingDelete
			}
			if deleteErr == nil && errors.Is(err, context.DeadlineExceeded) {
				return errors.Join(errAwaitingDelete, err)
			}
			return err
		}
		return engine.Store.ConfirmDeletion(context.WithoutCancel(ctx), task, item, decision.Action)
	case syncer.ActionDeleteLocal:
		if remote.Exists {
			return ErrChangedDuringTransfer
		}
		check, ok := engine.scans.Load(task.ID)
		if !ok {
			return errAwaitingScan
		}
		if verifier, ok := engine.Remote.(interface {
			CheckDirectory(context.Context, string) error
		}); ok {
			guard := check.(*directoryCheck)
			guard.once.Do(func() { guard.err = verifier.CheckDirectory(ctx, task.RemoteRoot) })
			if guard.err != nil {
				return guard.err
			}
		}
		currentRemote, err := engine.remoteSnapshot(ctx, task, item.Path)
		if err != nil {
			return err
		}
		if currentRemote.Exists {
			return ErrChangedDuringTransfer
		}
		if _, err := syncer.LocalPath(task.LocalRoot, item.Path); err != nil {
			return err
		}
		currentLocal, err := syncer.LocalSnapshotFor(ctx, localPath, true, local.ContentID)
		if err != nil {
			return err
		}
		if !syncer.ConfirmedVersion(currentLocal, local) {
			return ErrChangedDuringTransfer
		}
		if _, ok := engine.scans.Load(task.ID); !ok {
			return errAwaitingScan
		}
		listed, err := engine.Store.RemoteAbsenceUnconfirmed(ctx, task.ID, item.Path)
		if err != nil {
			return err
		}
		if listed {
			return errAwaitingScan
		}
		if err := task.CheckDirectories(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(localPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return engine.Store.ConfirmDeletion(context.WithoutCancel(ctx), task, item, decision.Action)
	default:
		return fmt.Errorf("unsupported sync action %d", decision.Action)
	}
}

func (engine *Engine) upload(ctx context.Context, task model.Task, relativePath, localPath string, local, remote syncer.Snapshot) error {
	if parent := path.Dir(relativePath); parent != "." && !remote.Exists {
		if err := engine.Remote.Mkdir(ctx, task.RemoteRoot, parent); err != nil {
			return fmt.Errorf("创建云端目录失败，%w", err)
		}
	}
	currentRemote, err := engine.remoteSnapshot(ctx, task, relativePath)
	if err != nil {
		return fmt.Errorf("上传前检查云端文件失败，%w", err)
	}
	if !syncer.ConfirmedVersion(currentRemote, remote) {
		return ErrChangedDuringTransfer
	}
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	if _, err := syncer.LocalPath(task.LocalRoot, relativePath); err != nil {
		return err
	}
	currentLocal, err := syncer.LocalSnapshot(ctx, localPath, false)
	if err != nil {
		return err
	}
	if !syncer.SameMetadata(currentLocal, local) {
		return ErrChangedDuringTransfer
	}
	copyFile := engine.Remote.CopyFile
	if !remote.Exists {
		copyFile = engine.Remote.CreateFile
	}
	if err := copyFile(ctx, task.LocalRoot, relativePath, task.RemoteRoot, relativePath); err != nil {
		return fmt.Errorf("上传文件失败，%w", err)
	}
	remoteAfter, err := engine.remoteSnapshot(ctx, task, relativePath)
	if err != nil {
		return fmt.Errorf("上传后检查云端文件失败，%w", err)
	}
	if !remoteAfter.Exists || syncer.DifferentSizes(local, remoteAfter) {
		return fmt.Errorf("上传结果尚未确认，%w", ErrChangedDuringTransfer)
	}
	if remoteAfter.ContentID != "" && local.ContentID != remoteAfter.ContentID {
		verified, err := syncer.LocalSnapshotFor(ctx, localPath, true, remoteAfter.ContentID)
		if err != nil {
			return err
		}
		if !syncer.SameMetadata(verified, local) || verified.ContentID != remoteAfter.ContentID {
			return fmt.Errorf("上传后内容校验未通过，%w", ErrChangedDuringTransfer)
		}
		local = verified
	}
	if err := task.CheckDirectories(); err != nil {
		return err
	}
	localAfter, err := syncer.LocalSnapshot(ctx, localPath, false)
	if err != nil {
		return err
	}
	if !syncer.SameMetadata(localAfter, local) {
		return ErrChangedDuringTransfer
	}
	return engine.Store.SaveTransfer(ctx, task, relativePath, syncer.Baseline{Local: local, Remote: remoteAfter}, syncer.ActionUpload)
}

func (engine *Engine) download(ctx context.Context, task model.Task, relativePath string, expectedLocal, expectedRemote syncer.Snapshot) (syncer.Snapshot, error) {
	targetPath, err := syncer.LocalPath(task.LocalRoot, relativePath)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
		return syncer.Snapshot{}, err
	}
	part, err := os.CreateTemp(filepath.Dir(targetPath), syncer.PartPrefix)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	partPath := part.Name()
	defer os.Remove(partPath)
	if err := part.Close(); err != nil {
		return syncer.Snapshot{}, err
	}
	partRelative, err := filepath.Rel(task.LocalRoot, partPath)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if err := engine.Remote.CopyFile(ctx, task.RemoteRoot, relativePath, task.LocalRoot, filepath.ToSlash(partRelative)); err != nil {
		return syncer.Snapshot{}, err
	}
	if err := task.CheckDirectories(); err != nil {
		return syncer.Snapshot{}, err
	}
	info, err := os.Lstat(partPath)
	if err != nil || !info.Mode().IsRegular() {
		return syncer.Snapshot{}, ErrChangedDuringTransfer
	}
	if meta, ok := expectedRemote.Metadata(); ok && meta.ModifiedNS != 0 && syncer.ModTimeNS(info.ModTime()) != meta.ModifiedNS {
		stamp := time.Unix(0, meta.ModifiedNS)
		if err := os.Chtimes(partPath, stamp, stamp); err != nil {
			return syncer.Snapshot{}, err
		}
	}
	partSnapshot, err := syncer.LocalSnapshotFor(ctx, partPath, true, expectedRemote.ContentID)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if !partSnapshot.Exists || syncer.DifferentSizes(partSnapshot, expectedRemote) || (expectedRemote.ContentID != "" && partSnapshot.ContentID != expectedRemote.ContentID) {
		return syncer.Snapshot{}, fmt.Errorf("下载后内容校验未通过，%w", ErrChangedDuringTransfer)
	}
	remoteAfter, err := engine.remoteSnapshot(ctx, task, relativePath)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if !syncer.ConfirmedVersion(remoteAfter, expectedRemote) {
		return syncer.Snapshot{}, ErrChangedDuringTransfer
	}
	if _, err := syncer.LocalPath(task.LocalRoot, relativePath); err != nil {
		return syncer.Snapshot{}, err
	}
	localCurrent, err := syncer.LocalSnapshotFor(ctx, targetPath, true, expectedLocal.ContentID)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if !syncer.ConfirmedVersion(localCurrent, expectedLocal) {
		return syncer.Snapshot{}, ErrChangedDuringTransfer
	}
	if err := task.CheckDirectories(); err != nil {
		return syncer.Snapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return syncer.Snapshot{}, err
	}
	if localCurrent.Exists && localCurrent.ContentID != "" && localCurrent.ContentID == partSnapshot.ContentID {
		return localCurrent, nil
	}
	if err := os.Rename(partPath, targetPath); err != nil {
		return syncer.Snapshot{}, err
	}
	installed, err := syncer.LocalSnapshot(ctx, targetPath, false)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if !installed.Exists || installed.Version != partSnapshot.Version || installed.FileID != partSnapshot.FileID {
		return syncer.Snapshot{}, ErrChangedDuringTransfer
	}
	installed.ContentID = partSnapshot.ContentID
	return installed, nil
}

func (engine *Engine) remoteSnapshot(ctx context.Context, task model.Task, relativePath string) (syncer.Snapshot, error) {
	entry, err := engine.Remote.Stat(ctx, task.RemoteRoot, relativePath)
	if errors.Is(err, rclone.ErrRemoteNotFound) {
		return syncer.Snapshot{}, nil
	}
	if err != nil {
		return syncer.Snapshot{}, err
	}
	if entry.IsDir {
		return syncer.Snapshot{}, fmt.Errorf("remote path %q is a directory", relativePath)
	}
	return syncer.RemoteSnapshot(entry.Size, syncer.ModTimeNS(entry.ModTime), entry.ID, entry.Hashes), nil
}

func retryDelay(attempts int) time.Duration {
	if attempts > 8 {
		attempts = 8
	}
	delay := time.Second * time.Duration(1<<attempts)
	if delay > 5*time.Minute {
		return 5 * time.Minute
	}
	return delay
}

func signal(channel chan<- struct{}) {
	select {
	case channel <- struct{}{}:
	default:
	}
}

func waitContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (engine *Engine) reportError(task model.Task, operation string, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	if engine.Store != nil {
		_ = engine.Store.RecordTaskError(context.Background(), task.ID, fmt.Errorf("%s: %w", operation, err))
	}
	if engine.OnError != nil {
		engine.OnError(task, operation, err)
	}
}
