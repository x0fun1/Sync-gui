package desktop

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"rclone-gui/internal/rclone"
	"rclone-gui/internal/syncer"
)

type ManualRequest struct {
	Direction  string `json:"direction"`
	LocalPath  string `json:"localPath"`
	RemoteName string `json:"remoteName"`
	RemotePath string `json:"remotePath"`
}

func (service *Service) manualRunning() bool {
	select {
	case <-service.manualDone:
		return false
	default:
		return service.manualDone != nil
	}
}

func (service *Service) TransferFile(request ManualRequest) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if service.manualRunning() {
		return errors.New("已有手动传输在执行")
	}
	remote, key, err := service.destination(request.RemoteName, request.RemotePath)
	if err != nil {
		return err
	}
	destination := remote.Name + ":" + key
	if key == "" || key == "/" || strings.HasSuffix(request.RemotePath, "/") {
		return errors.New("请填写包含文件名的完整远端路径")
	}
	if !filepath.IsAbs(request.LocalPath) {
		return errors.New("请选择本地文件")
	}
	if strings.HasPrefix(pathKey(request.LocalPath), pathKey(service.root)+"/") || samePath(request.LocalPath, service.info.ConfigPath) {
		return errors.New("请勿传输配置文件或应用数据")
	}
	parent, name := path.Split(key)
	toFS, err := directorySpec(remote, parent)
	if err != nil {
		return err
	}
	fromFS, fromKey := filepath.Dir(request.LocalPath), filepath.Base(request.LocalPath)
	toKey := name
	if remote.Type != "local" {
		if _, err := syncer.RclonePath(name); err != nil {
			toKey, err = syncer.NativePath(name)
			if err != nil {
				return err
			}
		}
	}
	switch request.Direction {
	case "upload":
		info, err := os.Lstat(request.LocalPath)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("请选取可读的普通文件")
		}
	case "download":
		if _, err := os.Lstat(request.LocalPath); !errors.Is(err, os.ErrNotExist) {
			return errors.New("下载不能覆盖已有文件，请换一个保存位置")
		}
		fromFS, fromKey, toFS, toKey = toFS, toKey, fromFS, fromKey
	default:
		return errors.New("请选择上传或下载")
	}
	var shared *rclone.Client
	if remote.Type == "pikpak" {
		if err := service.ensureClient(); err != nil {
			return err
		}
		shared = service.client
	}
	ctx, cancel := context.WithCancel(service.ctx)
	done := make(chan struct{})
	service.manualCancel = cancel
	service.manualDone = done
	options := service.options
	slots := service.slots
	service.mu.Lock()
	service.view.Active["manual"] = Transfer{Task: "手动传输", Path: destination, Action: request.Direction, At: time.Now()}
	service.mu.Unlock()
	service.notify()
	go func() {
		defer func() {
			// stopManual waits for done while holding ops.
			close(done)
			service.ops.Lock()
			service.closeIdleClient()
			service.ops.Unlock()
		}()
		defer cancel()
		err := func() error {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return ctx.Err()
			}
			if shared != nil {
				return shared.CopyNew(ctx, fromFS, fromKey, toFS, toKey)
			}
			client, err := rclone.Start(ctx, options)
			if err != nil {
				return err
			}
			defer client.Close()
			return client.CopyNew(ctx, fromFS, fromKey, toFS, toKey)
		}()
		service.mu.Lock()
		delete(service.view.Active, "manual")
		service.mu.Unlock()
		switch {
		case ctx.Err() != nil:
			service.record("cancel", "手动传输", destination, "已取消")
		case err != nil:
			service.record("error", "手动传输", destination, err.Error())
		default:
			service.record(request.Direction, "手动传输", destination, "")
		}
	}()
	return nil
}

func (service *Service) stopManual() {
	if service.manualCancel != nil {
		service.manualCancel()
		<-service.manualDone
		service.manualDone = nil
		service.manualCancel = nil
	}
}

func (service *Service) CancelTransfer() {
	service.ops.Lock()
	defer service.ops.Unlock()
	service.stopManual()
}
