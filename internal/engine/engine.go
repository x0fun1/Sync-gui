package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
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
	snapshotBatchSize  = 256
	claimLease         = 30 * time.Minute
	internalPartPrefix = ".rclone-sync-part-"
)

var ErrChangedDuringTransfer = errors.New("source changed during transfer")

type Remote interface {
	List(context.Context, string, bool, func(rclone.Entry) error) error
	Stat(context.Context, string, string) (rclone.Entry, error)
	CopyFile(context.Context, string, string, string, string) error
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
	OnConflict     func(model.Task, string, string)
	OnChange       func(model.Task, syncer.Change)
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

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	workSignal := make(chan struct{}, 1)
	queueDone := make(chan string, len(tasks))
	var monitors sync.WaitGroup
	var processors sync.WaitGroup
	active := make(map[string]bool)

	for _, task := range tasks {
		if !task.Enabled {
			continue
		}
		monitors.Add(1)
		go func(task model.Task) {
			defer monitors.Done()
			engine.runTask(runCtx, task, workSignal)
		}(task)
	}

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	schedule := func() {
		for len(active) < engine.Settings.MaxParallelTasks {
			started := false
			for _, task := range tasks {
				if !task.Enabled || active[task.ID] {
					continue
				}
				pending, err := engine.Store.Pending(runCtx, task.ID, 1, time.Now())
				if err != nil {
					engine.reportError(task, "读取待处理队列", err)
					continue
				}
				if len(pending) == 0 {
					continue
				}
				active[task.ID] = true
				processors.Add(1)
				go func(task model.Task) {
					defer processors.Done()
					engine.processTaskQueue(runCtx, task, workSignal)
					select {
					case queueDone <- task.ID:
					case <-runCtx.Done():
					}
				}(task)
				started = true
				if len(active) >= engine.Settings.MaxParallelTasks {
					break
				}
			}
			if !started || len(active) >= engine.Settings.MaxParallelTasks {
				return
			}
		}
	}

	for {
		schedule()
		select {
		case <-ctx.Done():
			cancel()
			monitors.Wait()
			processors.Wait()
			return nil
		case taskID := <-queueDone:
			delete(active, taskID)
			signal(workSignal)
		case <-workSignal:
		case <-ticker.C:
		}
	}
}

func (engine *Engine) runTask(ctx context.Context, task model.Task, workSignal chan<- struct{}) {
	changes := make(chan syncer.Change, 1024)
	var monitors sync.WaitGroup
	monitors.Add(2)
	go func() {
		defer monitors.Done()
		engine.watchLocal(ctx, task, changes, workSignal)
	}()
	go func() {
		defer monitors.Done()
		engine.pollRemote(ctx, task, workSignal)
	}()
	defer monitors.Wait()

	for {
		select {
		case <-ctx.Done():
			return
		case change := <-changes:
			if engine.OnChange != nil {
				engine.OnChange(task, change)
			}
			if err := engine.handleLocalChange(ctx, task, change); err != nil {
				engine.reportError(task, "处理本地变更", err)
				continue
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
		if err := engine.reconcileLocal(ctx, task); err != nil {
			engine.reportError(task, "本地恢复扫描", err)
		} else {
			signal(workSignal)
		}

		select {
		case <-ctx.Done():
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
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := engine.reconcileRemote(ctx, task); err != nil {
			if ctx.Err() == nil {
				engine.reportError(task, "远端变更扫描", err)
			}
		} else {
			signal(workSignal)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (engine *Engine) handleLocalChange(ctx context.Context, task model.Task, change syncer.Change) error {
	if isInternalPart(change.Path) {
		return nil
	}
	if change.Path == "." || change.Kind == syncer.ChangeRescan && change.Path == "." {
		return engine.reconcileLocal(ctx, task)
	}
	if change.IsDir {
		if change.Kind == syncer.ChangeDelete {
			return engine.Store.EnqueueSubtreeDelete(ctx, task.ID, change.Path)
		}
		return engine.enqueueLocalSubtree(ctx, task, change.Path)
	}
	return engine.Store.Enqueue(ctx, task.ID, change)
}

func (engine *Engine) reconcileLocal(ctx context.Context, task model.Task) error {
	epoch, err := engine.Store.NextLocalEpoch(ctx, task.ID)
	if err != nil {
		return err
	}
	batch := make([]state.RemoteEntry, 0, snapshotBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := engine.Store.RecordLocalEntries(ctx, task.ID, epoch, batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	err = filepath.WalkDir(task.LocalRoot, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if current == task.LocalRoot {
			return nil
		}
		if isInternalPart(entry.Name()) {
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
		snapshot, err := syncer.LocalSnapshot(ctx, current, false)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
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
	return engine.Store.QueueLocalChanges(ctx, task.ID, epoch)
}

func (engine *Engine) enqueueLocalSubtree(ctx context.Context, task model.Task, relativeRoot string) error {
	cleanRoot, err := syncer.NormalizeRelativePath(relativeRoot)
	if err != nil {
		return err
	}
	fullRoot := filepath.Join(task.LocalRoot, filepath.FromSlash(cleanRoot))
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
		if walkErr != nil {
			return walkErr
		}
		if isInternalPart(entry.Name()) {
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

func (engine *Engine) reconcileRemote(ctx context.Context, task model.Task) error {
	epoch, err := engine.Store.NextRemoteEpoch(ctx, task.ID)
	if err != nil {
		return err
	}
	batch := make([]state.RemoteEntry, 0, snapshotBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := engine.Store.RecordRemoteEntries(ctx, task.ID, epoch, batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	err = engine.Remote.List(ctx, task.RemoteRoot, true, func(entry rclone.Entry) error {
		if entry.IsDir || entry.Path == "" {
			return nil
		}
		cleanPath, err := syncer.NormalizeRelativePath(entry.Path)
		if err != nil || cleanPath == "." {
			if err == nil {
				err = errors.New("remote listing returned an empty file path")
			}
			return fmt.Errorf("invalid remote file path %q: %w", entry.Path, err)
		}
		if isInternalPart(cleanPath) {
			return nil
		}
		batch = append(batch, state.RemoteEntry{
			Path: cleanPath,
			Snapshot: syncer.RemoteSnapshot(
				entry.Size,
				entry.ModTime.UnixNano(),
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
	return engine.Store.QueueRemoteChanges(ctx, task.ID, epoch)
}

func (engine *Engine) processTaskQueue(ctx context.Context, task model.Task, workSignal chan<- struct{}) {
	workerCount := engine.Settings.TransfersPerTask
	var workers sync.WaitGroup
	var successful atomic.Int64
	var failed atomic.Bool
	workers.Add(workerCount)
	for workerIndex := 0; workerIndex < workerCount; workerIndex++ {
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				items, err := engine.Store.ClaimPending(ctx, task.ID, 1, time.Now(), claimLease)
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
				if err := engine.processEvent(ctx, task, item); err != nil {
					if ctx.Err() != nil {
						_ = engine.Store.ReleasePending(context.Background(), task.ID, item)
						return
					}
					failed.Store(true)
					delay := retryDelay(item.Attempts)
					if retryErr := engine.Store.RetryPending(ctx, task.ID, item, err, delay); retryErr != nil {
						engine.reportError(task, "保存重试状态", retryErr)
					}
					engine.reportError(task, item.Path, err)
				} else if err := engine.Store.Complete(ctx, task.ID, item); err != nil {
					if ctx.Err() != nil {
						_ = engine.Store.ReleasePending(context.Background(), task.ID, item)
						return
					}
					failed.Store(true)
					engine.reportError(task, "完成待处理任务", err)
				} else {
					successful.Add(1)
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
}

func (engine *Engine) processEvent(ctx context.Context, task model.Task, item state.PendingEvent) error {
	if item.Path == "." {
		return engine.reconcileLocal(ctx, task)
	}
	if item.IsDir {
		return errors.New("directory event was not expanded into file paths")
	}
	localPath := filepath.Join(task.LocalRoot, filepath.FromSlash(item.Path))
	if engine.StableInterval > 0 {
		if _, err := os.Lstat(localPath); err == nil {
			if _, err := syncer.WaitForStableFile(ctx, localPath, engine.StableInterval, 2); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return ErrChangedDuringTransfer
				}
				return err
			}
		}
	}
	local, err := syncer.LocalSnapshot(ctx, localPath, true)
	if err != nil {
		if errors.Is(err, syncer.ErrSnapshotChanged) || errors.Is(err, os.ErrNotExist) {
			return ErrChangedDuringTransfer
		}
		return err
	}
	remote, err := engine.remoteSnapshot(ctx, task, item.Path)
	if err != nil {
		return err
	}
	baseline, _, err := engine.Store.LoadBaseline(ctx, task.ID, item.Path)
	if err != nil {
		return err
	}
	decision := syncer.Resolve(baseline, local, remote)
	switch decision.Action {
	case syncer.ActionNoop:
		if decision.Baseline != baseline {
			return engine.Store.SaveBaseline(ctx, task.ID, item.Path, decision.Baseline)
		}
		return nil
	case syncer.ActionUpload:
		return engine.upload(ctx, task, item.Path, localPath, local, remote)
	case syncer.ActionDownload:
		localAfter, err := engine.download(ctx, task, item.Path, local, remote, item.Path)
		if err != nil {
			return err
		}
		return engine.Store.SaveBaseline(ctx, task.ID, item.Path, syncer.Baseline{Local: localAfter, Remote: remote})
	case syncer.ActionDeleteRemote:
		if local.Exists {
			return ErrChangedDuringTransfer
		}
		currentRemote, err := engine.remoteSnapshot(ctx, task, item.Path)
		if err != nil {
			return err
		}
		if !sameSnapshot(currentRemote, remote) {
			return ErrChangedDuringTransfer
		}
		if err := engine.Remote.DeleteFile(ctx, task.RemoteRoot, item.Path); err != nil && !errors.Is(err, rclone.ErrRemoteNotFound) {
			return err
		}
		return engine.Store.SaveBaseline(ctx, task.ID, item.Path, syncer.Baseline{})
	case syncer.ActionDeleteLocal:
		if remote.Exists {
			return ErrChangedDuringTransfer
		}
		currentLocal, err := syncer.LocalSnapshot(ctx, localPath, true)
		if err != nil {
			return err
		}
		if !sameSnapshot(currentLocal, local) {
			return ErrChangedDuringTransfer
		}
		if err := os.Remove(localPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return engine.Store.SaveBaseline(ctx, task.ID, item.Path, syncer.Baseline{})
	case syncer.ActionConflict:
		conflictPath := ""
		if remote.Exists {
			conflictPath, err = engine.preserveRemoteConflict(ctx, task, item.Path, local, remote)
			if err != nil {
				return err
			}
		}
		if engine.OnConflict != nil {
			engine.OnConflict(task, item.Path, conflictPath)
		}
		return engine.Store.SaveBaseline(ctx, task.ID, item.Path, syncer.Baseline{Local: local, Remote: remote})
	default:
		return fmt.Errorf("unsupported sync action %d", decision.Action)
	}
}

func (engine *Engine) upload(ctx context.Context, task model.Task, relativePath, localPath string, local, remote syncer.Snapshot) error {
	currentRemote, err := engine.remoteSnapshot(ctx, task, relativePath)
	if err != nil {
		return fmt.Errorf("stat remote before upload: %w", err)
	}
	if !sameSnapshot(currentRemote, remote) {
		return fmt.Errorf("remote changed before upload: %w", ErrChangedDuringTransfer)
	}
	remoteParent := path.Dir(relativePath)
	if remoteParent != "." && remoteParent != "" {
		if err := engine.Remote.Mkdir(ctx, task.RemoteRoot, remoteParent); err != nil {
			return fmt.Errorf("create remote parent: %w", err)
		}
	}
	if err := engine.Remote.CopyFile(ctx, task.LocalRoot, relativePath, task.RemoteRoot, relativePath); err != nil {
		return fmt.Errorf("copy local file to remote: %w", err)
	}
	localAfterMetadata, err := syncer.LocalSnapshot(ctx, localPath, false)
	if err != nil {
		return err
	}
	if !sameLocalMetadata(localAfterMetadata, local) {
		return fmt.Errorf("local metadata changed during upload: %w", ErrChangedDuringTransfer)
	}
	remoteAfter, err := engine.remoteSnapshot(ctx, task, relativePath)
	if err != nil {
		return fmt.Errorf("stat remote after upload: %w", err)
	}
	if !remoteAfter.Exists {
		return fmt.Errorf("remote file is missing after upload: %w", ErrChangedDuringTransfer)
	}
	if local.ContentID != "" && remoteAfter.ContentID != "" && local.ContentID != remoteAfter.ContentID {
		return fmt.Errorf("uploaded content hash differs from local source: %w", ErrChangedDuringTransfer)
	}
	return engine.Store.SaveBaseline(ctx, task.ID, relativePath, syncer.Baseline{Local: local, Remote: remoteAfter})
}

func (engine *Engine) download(ctx context.Context, task model.Task, relativePath string, expectedLocal, expectedRemote syncer.Snapshot, destinationRelative string) (syncer.Snapshot, error) {
	targetPath := filepath.Join(task.LocalRoot, filepath.FromSlash(destinationRelative))
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
		return syncer.Snapshot{}, err
	}
	partFile, err := os.CreateTemp(filepath.Dir(targetPath), internalPartPrefix)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	partPath := partFile.Name()
	if err := partFile.Close(); err != nil {
		os.Remove(partPath)
		return syncer.Snapshot{}, err
	}
	if err := os.Remove(partPath); err != nil {
		return syncer.Snapshot{}, err
	}
	partRelative, err := filepath.Rel(task.LocalRoot, partPath)
	if err != nil {
		return syncer.Snapshot{}, err
	}
	partRelative = filepath.ToSlash(partRelative)
	if err := engine.Remote.CopyFile(ctx, task.RemoteRoot, relativePath, task.LocalRoot, partRelative); err != nil {
		os.Remove(partPath)
		return syncer.Snapshot{}, err
	}
	remoteAfter, err := engine.remoteSnapshot(ctx, task, relativePath)
	if err != nil {
		os.Remove(partPath)
		return syncer.Snapshot{}, err
	}
	if !sameSnapshot(remoteAfter, expectedRemote) {
		os.Remove(partPath)
		return syncer.Snapshot{}, ErrChangedDuringTransfer
	}
	partSnapshot, err := syncer.LocalSnapshot(ctx, partPath, true)
	if err != nil {
		os.Remove(partPath)
		return syncer.Snapshot{}, err
	}
	if expectedRemote.ContentID != "" && partSnapshot.ContentID != expectedRemote.ContentID {
		os.Remove(partPath)
		return syncer.Snapshot{}, fmt.Errorf("downloaded content hash differs from remote: %w", ErrChangedDuringTransfer)
	}
	localCurrent, err := syncer.LocalSnapshot(ctx, targetPath, true)
	if err != nil {
		os.Remove(partPath)
		return syncer.Snapshot{}, err
	}
	if !sameSnapshot(localCurrent, expectedLocal) {
		os.Remove(partPath)
		return syncer.Snapshot{}, ErrChangedDuringTransfer
	}
	if err := os.Rename(partPath, targetPath); err != nil {
		os.Remove(partPath)
		return syncer.Snapshot{}, err
	}
	return partSnapshot, nil
}

func (engine *Engine) preserveRemoteConflict(ctx context.Context, task model.Task, relativePath string, local, remote syncer.Snapshot) (string, error) {
	extension := path.Ext(relativePath)
	base := strings.TrimSuffix(relativePath, extension)
	digest := sha256.Sum256([]byte(remote.Version))
	suffix := hex.EncodeToString(digest[:4])
	for index := 0; index < 100; index++ {
		name := base + ".conflict-" + suffix
		if index > 0 {
			name += fmt.Sprintf("-%d", index+1)
		}
		candidate := name + extension
		target := filepath.Join(task.LocalRoot, filepath.FromSlash(candidate))
		current, err := syncer.LocalSnapshot(ctx, target, true)
		if err != nil {
			return "", err
		}
		if current.Exists {
			if remote.ContentID != "" && current.ContentID == remote.ContentID {
				return candidate, nil
			}
			continue
		}
		if !local.Exists {
			parent := path.Dir(candidate)
			if parent != "." {
				if err := os.MkdirAll(filepath.Join(task.LocalRoot, filepath.FromSlash(parent)), 0o700); err != nil {
					return "", err
				}
			}
		}
		if _, err := engine.download(ctx, task, relativePath, syncer.Snapshot{}, remote, candidate); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", err
		}
		return candidate, nil
	}
	return "", errors.New("could not allocate a conflict filename")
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
	return syncer.RemoteSnapshot(entry.Size, entry.ModTime.UnixNano(), entry.ID, entry.Hashes), nil
}

func sameSnapshot(left, right syncer.Snapshot) bool {
	if left.Exists != right.Exists {
		return false
	}
	if !left.Exists {
		return true
	}
	return left.Version == right.Version && (left.ContentID == "" || right.ContentID == "" || left.ContentID == right.ContentID)
}

func sameLocalMetadata(left, right syncer.Snapshot) bool {
	if left.Exists != right.Exists {
		return false
	}
	if !left.Exists {
		return true
	}
	return left.Version == right.Version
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

func isInternalPart(value string) bool {
	return strings.HasPrefix(path.Base(strings.ReplaceAll(value, "\\", "/")), internalPartPrefix)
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
	if err == nil {
		return
	}
	if engine.Store != nil {
		_ = engine.Store.RecordTaskError(context.Background(), task.ID, fmt.Errorf("%s: %w", operation, err))
	}
	if engine.OnError != nil {
		engine.OnError(task, operation, err)
	}
}
