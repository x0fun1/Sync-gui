package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rclone-gui/internal/config"
	"rclone-gui/internal/engine"
	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/state"
	"rclone-gui/internal/syncer"
)

type Service struct {
	ctx          context.Context
	cancel       context.CancelFunc
	root         string
	store        *state.Store
	ops          sync.Mutex
	settings     config.Settings
	route        config.Route
	options      rclone.Options
	unlock       string
	info         rclone.Installation
	client       *rclone.Client
	runners      map[string]func()
	slots        chan struct{}
	wizard       *rclone.Wizard
	authCancel   context.CancelFunc
	authTimer    *time.Timer
	manualCancel context.CancelFunc
	manualDone   chan struct{}
	changed      chan struct{}
	mu           sync.RWMutex
	view         Status
	closed       bool
}

func Open(parent context.Context, root string) (*Service, error) {
	store, err := state.Open(filepath.Join(root, "state.db"))
	if err != nil {
		return nil, err
	}
	settings, err := store.Settings()
	if err != nil {
		store.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	service := &Service{
		ctx: ctx, cancel: cancel, root: root, store: store, settings: settings,
		runners: map[string]func(){}, changed: make(chan struct{}, 1),
		view: Status{Running: map[string]bool{}, Checked: map[string]time.Time{}, Issues: map[string]string{}, Active: map[string]Transfer{}, Busy: "正在检测 Rclone", Download: -1},
	}
	return service, nil
}

func (service *Service) Close() {
	service.cancel()
	service.ops.Lock()
	defer service.ops.Unlock()
	if service.closed {
		return
	}
	service.closed = true
	service.cancelAuthLocked()
	service.stopAll()
	_ = service.store.Close()
}

func (service *Service) busy(message string) {
	service.mu.Lock()
	service.view.Busy = message
	service.mu.Unlock()
	service.notify()
}

func (service *Service) available() error {
	if service.ctx.Err() != nil {
		return errors.New("同步服务正在退出")
	}
	if service.wizard != nil {
		return errors.New("请完成或取消正在进行的存储认证")
	}
	return nil
}

func (service *Service) Refresh() error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	service.reconfigure()
	return nil
}

func (service *Service) Unlock(secret string) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	service.unlock = secret
	service.reconfigure()
	if service.info.Issue != "" {
		service.unlock = ""
		return errors.New(service.info.Issue)
	}
	return nil
}

func (service *Service) reconfigure() {
	service.busy("正在检测 Rclone")
	defer service.busy("")
	service.stopAll()
	settings := service.settings
	service.slots = make(chan struct{}, settings.MaxParallelTasks)
	service.options = rclone.Options{
		Binary: settings.BinaryPath, ConfigPath: settings.ConfigPath,
		Checkers: settings.CheckersPerTask, Transfers: settings.TransfersPerTask,
	}
	login, err := config.ReadLogin(settings.Proxy.CredentialRef)
	var route config.Route
	if err == nil {
		route, err = config.Resolve(settings.Proxy, login)
	}
	service.route = route
	if err != nil {
		service.info = rclone.Installation{DownloadVersion: rclone.DownloadVersion, Issue: err.Error()}
	} else {
		service.options.Environment = route.Environment()
		if service.unlock != "" {
			service.options.Environment = append(service.options.Environment, "RCLONE_CONFIG_PASS="+service.unlock)
		}
		service.info = rclone.Probe(service.ctx, service.root, service.options)
		service.options.Binary = service.info.Binary
		service.options.ConfigPath = service.info.ConfigPath
		service.options.Remotes = service.info.Remotes
	}
	service.mu.Lock()
	service.view.Rclone = service.info
	service.view.Network = service.route.Description
	service.view.Issues = map[string]string{}
	service.mu.Unlock()
	service.resume()
}

func (service *Service) resume() {
	if service.ctx.Err() != nil || service.info.Issue != "" || service.wizard != nil {
		return
	}
	tasks, err := service.store.Tasks(service.ctx)
	if err != nil {
		service.issue("service", err)
		return
	}
	for _, task := range tasks {
		if !task.Enabled || task.Draft || service.runners[task.ID] != nil {
			continue
		}
		if err := service.startTask(task); err != nil {
			service.stopTask(task.ID)
			service.issue(task.ID, err)
		}
	}
}

func (service *Service) startTask(task model.Task) error {
	name, _, _ := strings.Cut(task.RemoteRoot, ":")
	remote, ok := service.info.Remote(name)
	if !ok || remote.Type != task.Provider || service.info.ConfigPath != task.ConfigPath {
		return errors.New("原存储连接或配置已变化，请恢复原配置或新建任务")
	}
	if err := service.checkProvider(remote.Type); err != nil {
		return err
	}
	needsIdentity := task.LocalDirectoryID == "" || (task.LocalRemote != "" && task.RemoteDirectoryID == "")
	if err := task.BindDirectories(); err != nil {
		return err
	}
	if err := service.ensureClient(); err != nil {
		return err
	}
	if task.LocalRemote != "" || remote.Type == "alias" || remote.Type == "local" {
		ctx, cancel := context.WithTimeout(service.ctx, 10*time.Second)
		defer cancel()
		fs, err := service.client.FSInfo(ctx, task.RemoteRoot)
		if err != nil {
			return err
		}
		if fs.Features.IsLocal || task.LocalRemote != "" {
			actual, err := localRoot(fs)
			if err != nil || !samePath(actual, task.LocalRemote) || syncer.CheckRoot(actual) != nil {
				return errors.New("目标目录不可用或已更改，已阻止同步")
			}
		}
	}
	if needsIdentity {
		if err := service.store.AdoptDirectories(service.ctx, task); err != nil {
			return err
		}
	}
	syncEngine := &engine.Engine{
		Store: service.store, Remote: service.client, Settings: service.settings,
		StableInterval: 160 * time.Millisecond,
		OnQueue:        service.notify,
		OnTransfer:     service.transfer,
		OnScan:         service.scanned,
		OnLocalReady:   service.localReady,
		OnComplete:     service.completed,
		OnError: func(task model.Task, operation string, err error) {
			service.taskIssue(task.ID, task.Name, errors.New(operation+" · "+err.Error()))
		},
	}
	runCtx, cancel := context.WithCancel(service.ctx)
	done := make(chan struct{})
	slots := service.slots
	service.runners[task.ID] = func() { cancel(); <-done }
	service.mu.Lock()
	service.view.Running[task.ID] = true
	delete(service.view.Issues, task.ID)
	service.mu.Unlock()
	go func() { defer close(done); syncEngine.RunTask(runCtx, task, slots) }()
	service.notify()
	return nil
}

func (service *Service) monitorClient(client *rclone.Client) {
	<-client.Done()
	service.ops.Lock()
	if service.client != client || service.ctx.Err() != nil {
		service.ops.Unlock()
		return
	}
	service.stopAll()
	service.issue("service", errors.New("同步引擎已退出，稍后将自动恢复"))
	service.ops.Unlock()
	select {
	case <-service.ctx.Done():
		return
	case <-time.After(5 * time.Second):
	}
	service.ops.Lock()
	defer service.ops.Unlock()
	if service.ctx.Err() == nil && service.client == nil && service.wizard == nil {
		service.mu.Lock()
		delete(service.view.Issues, "service")
		service.mu.Unlock()
		service.resume()
		service.notify()
	}
}

func (service *Service) stopTask(id string) {
	if stop := service.runners[id]; stop != nil {
		stop()
		delete(service.runners, id)
	}
	service.mu.Lock()
	delete(service.view.Running, id)
	delete(service.view.Checked, id)
	delete(service.view.Issues, id)
	service.mu.Unlock()
	service.closeIdleClient()
}

func (service *Service) closeIdleClient() {
	if len(service.runners) == 0 && service.client != nil && !service.manualRunning() {
		_ = service.client.Close()
		service.client = nil
	}
}

func (service *Service) stopAll() {
	service.stopManual()
	for id := range service.runners {
		service.stopTask(id)
	}
	if service.client != nil {
		_ = service.client.Close()
		service.client = nil
	}
}

func (service *Service) ready() error {
	if err := service.available(); err != nil {
		return err
	}
	if service.info.Issue != "" {
		return errors.New(service.info.Issue)
	}
	if service.info.Version == "" {
		return errors.New("请先在设置中检测或安装 Rclone")
	}
	return nil
}

func (service *Service) checkProvider(provider string) error {
	if !service.route.Enabled() {
		return nil
	}
	switch provider {
	case "smb", "hdfs", "storj", "tardigrade":
		return errors.New("此后端无法保证使用已设置的代理，已阻止连接")
	}
	return nil
}

// Called under ops. Keep one RC process from validation through the first
// scan, including when a manual PikPak transfer starts before any tasks.
func (service *Service) ensureClient() error {
	if service.client != nil {
		return nil
	}
	client, err := rclone.Start(service.ctx, service.options)
	if err != nil {
		return err
	}
	service.client = client
	go service.monitorClient(client)
	return nil
}

func (service *Service) temporaryClient() (*rclone.Client, func(), error) {
	err := service.ensureClient()
	if err != nil {
		return nil, nil, err
	}
	return service.client, service.closeIdleClient, nil
}

func DefaultRoot() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "RcloneSync"), nil
}
