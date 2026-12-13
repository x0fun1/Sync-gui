package watch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
	"rclone-gui/internal/syncer"
)

type Local struct {
	root       string
	watcher    *fsnotify.Watcher
	changes    chan<- syncer.Change
	mu         sync.Mutex
	watched    map[string]bool
	treeOps    chan treeOperation
	treeErrors chan error
}

type treeOperation struct {
	path     string
	relative string
	add      bool
}

func NewLocal(root string, changes chan<- syncer.Change) (*Local, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("local sync root must be a directory")
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	local := &Local{
		root:       absRoot,
		watcher:    watcher,
		changes:    changes,
		watched:    make(map[string]bool),
		treeOps:    make(chan treeOperation, 128),
		treeErrors: make(chan error, 8),
	}
	if err := local.addTree(absRoot); err != nil {
		watcher.Close()
		return nil, err
	}
	return local, nil
}

func (local *Local) Run(ctx context.Context) error {
	operationsCtx, stopOperations := context.WithCancel(ctx)
	operationsDone := make(chan struct{})
	go func() {
		defer close(operationsDone)
		local.runTreeOperations(operationsCtx)
	}()
	var closeOnce sync.Once
	closeWatcher := func() {
		closeOnce.Do(func() { _ = local.watcher.Close() })
	}
	defer func() {
		stopOperations()
		closeWatcher()
		<-operationsDone
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-local.watcher.Events:
			if !ok {
				return nil
			}
			if err := local.handleEvent(ctx, event); err != nil {
				return err
			}
		case watcherErr, ok := <-local.watcher.Errors:
			if !ok {
				return nil
			}
			if errors.Is(watcherErr, fsnotify.ErrEventOverflow) {
				if err := local.send(ctx, syncer.Change{Path: ".", Kind: syncer.ChangeRescan, IsDir: true}); err != nil {
					return err
				}
				continue
			}
			return watcherErr
		case operationErr := <-local.treeErrors:
			return operationErr
		}
	}
}

func (local *Local) runTreeOperations(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case operation := <-local.treeOps:
			var err error
			if operation.add {
				err = local.addTree(operation.path)
				if err == nil {
					err = local.send(ctx, syncer.Change{Path: operation.relative, Kind: syncer.ChangeRescan, IsDir: true})
				}
			} else {
				local.removeWatches(operation.path)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				select {
				case local.treeErrors <- err:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (local *Local) addTree(root string) error {
	return filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		local.mu.Lock()
		watched, exists := local.watched[current]
		local.mu.Unlock()
		if exists && watched {
			return nil
		}
		if err := local.watcher.Add(current); err != nil {
			local.mu.Lock()
			delete(local.watched, current)
			local.mu.Unlock()
			return err
		}
		local.mu.Lock()
		local.watched[current] = true
		local.mu.Unlock()
		return nil
	})
}

func (local *Local) handleEvent(ctx context.Context, event fsnotify.Event) error {
	if strings.HasPrefix(filepath.Base(event.Name), ".rclone-sync-part-") {
		return nil
	}
	cleanPath, err := filepath.Abs(event.Name)
	if err != nil {
		return err
	}
	relativePath, err := filepath.Rel(local.root, cleanPath)
	if err != nil {
		return err
	}
	if relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
		return nil
	}
	if relativePath == "." {
		relativePath = "."
	} else {
		relativePath = filepath.ToSlash(relativePath)
	}

	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		if relativePath == "." {
			return errors.New("本地同步目录已被移除或重命名")
		}
		wasDir := local.directoryKnown(cleanPath)
		if wasDir {
			if err := local.queueTreeOperation(ctx, treeOperation{path: cleanPath}); err != nil {
				return err
			}
		}
		return local.send(ctx, syncer.Change{Path: relativePath, Kind: syncer.ChangeDelete, IsDir: wasDir})
	}
	if event.Op&(fsnotify.Create|fsnotify.Write) == 0 {
		return nil
	}

	info, statErr := os.Lstat(cleanPath)
	if statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if statErr == nil && info.IsDir() {
		if event.Op&fsnotify.Create == 0 && local.directoryKnown(cleanPath) {
			return nil
		}
		local.markDirectoryPending(cleanPath)
		return local.queueTreeOperation(ctx, treeOperation{path: cleanPath, relative: relativePath, add: true})
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		return nil
	}
	if statErr != nil {
		return statErr
	}
	return local.send(ctx, syncer.Change{Path: relativePath, Kind: syncer.ChangeUpsert})
}

func (local *Local) directoryKnown(root string) bool {
	local.mu.Lock()
	defer local.mu.Unlock()
	_, exists := local.watched[root]
	return exists
}

func (local *Local) markDirectoryPending(root string) {
	local.mu.Lock()
	if _, exists := local.watched[root]; !exists {
		local.watched[root] = false
	}
	local.mu.Unlock()
}

func (local *Local) removeWatches(root string) {
	var paths []string
	local.mu.Lock()
	for watched := range local.watched {
		if watched == root || strings.HasPrefix(watched, root+string(filepath.Separator)) {
			paths = append(paths, watched)
			delete(local.watched, watched)
		}
	}
	local.mu.Unlock()
	for _, path := range paths {
		_ = local.watcher.Remove(path)
	}
}

func (local *Local) queueTreeOperation(ctx context.Context, operation treeOperation) error {
	select {
	case local.treeOps <- operation:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		return errors.New("local watcher directory-operation queue is full")
	}
}

func (local *Local) send(ctx context.Context, change syncer.Change) error {
	select {
	case local.changes <- change:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
