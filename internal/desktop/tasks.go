package desktop

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"rclone-gui/internal/model"
	"rclone-gui/internal/rclone"
	"rclone-gui/internal/syncer"
)

type TaskRequest struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	LocalRoot       string `json:"localRoot"`
	RemoteName      string `json:"remoteName"`
	RemotePath      string `json:"remotePath"`
	PollSeconds     int    `json:"pollSeconds"`
	CreateDirectory bool   `json:"createDirectory"`
	ConfirmDeletes  bool   `json:"confirmDeletes"`
}

func (service *Service) destination(name, location string) (rclone.RemoteInfo, string, error) {
	if err := service.ready(); err != nil {
		return rclone.RemoteInfo{}, "", err
	}
	remote, exists := service.info.Remote(name)
	if !exists || strings.ContainsAny(name, ":,\n\r") || strings.HasPrefix(name, "-") {
		return remote, "", errors.New("请选择已配置的存储连接")
	}
	if err := service.checkProvider(remote.Type); err != nil {
		return remote, "", err
	}
	location = strings.TrimSpace(location)
	if remote.Type == "local" {
		if !filepath.IsAbs(location) {
			return remote, "", errors.New("本地存储目标需要填写绝对路径")
		}
		location = filepath.ToSlash(filepath.Clean(location))
	} else {
		if strings.ContainsAny(location, "\\\r\n\x00") {
			return remote, "", errors.New("远端路径请使用正斜杠分隔目录")
		}
		for _, segment := range strings.Split(location, "/") {
			if segment == "." || segment == ".." {
				return remote, "", errors.New("远端路径不能包含 . 或 .. 目录")
			}
		}
		if location != "" {
			location = path.Clean(location)
		}
	}
	return remote, location, nil
}

// A saved task root is an Rclone filesystem spec. Convert only on entry, never
// reinterpret or rewrite roots from an earlier version when resuming a task.
func directorySpec(remote rclone.RemoteInfo, directory string) (string, error) {
	var err error
	if remote.Type == "local" {
		directory, err = rclone.LocalFilesystem(directory)
	} else if dir := strings.Trim(directory, "/"); dir != "" {
		key, convertErr := syncer.RclonePath(dir)
		if convertErr != nil {
			// A cloud path copied from another device can already be in
			// Rclone form (for example, a colon on Windows).
			if _, err := syncer.NativePath(dir); err != nil {
				return "", convertErr
			}
			key = dir
		}
		directory = strings.Replace(directory, dir, key, 1)
	}
	if err != nil {
		return "", err
	}
	return remote.Name + ":" + directory, nil
}

func (service *Service) directory(name, location string) (rclone.RemoteInfo, string, error) {
	remote, dir, err := service.destination(name, location)
	if err != nil {
		return remote, "", err
	}
	spec, err := directorySpec(remote, dir)
	return remote, spec, err
}

func (service *Service) CheckRemote(name, location string) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	_, destination, err := service.directory(name, location)
	if err != nil {
		return err
	}
	client, closeClient, err := service.temporaryClient()
	if err != nil {
		return err
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(service.ctx, 30*time.Second)
	defer cancel()
	visible := errors.New("listing confirmed")
	err = client.List(ctx, destination, false, func(rclone.Entry) error { return visible })
	if errors.Is(err, visible) {
		return nil
	}
	return err
}

func (service *Service) SaveTask(request TaskRequest) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	request.Name = strings.TrimSpace(request.Name)
	if len([]rune(request.Name)) > 80 || strings.TrimSpace(request.Name) == "" {
		return errors.New("请输入 1 到 80 个字符的任务名称")
	}
	if !filepath.IsAbs(strings.TrimSpace(request.LocalRoot)) {
		return errors.New("请选择本地文件夹")
	}
	if request.PollSeconds < 5 || request.PollSeconds > 3600 {
		return errors.New("远端检查间隔应在 5 到 3600 秒之间")
	}
	task, err := model.NewDraft(request.Name, request.LocalRoot)
	if err != nil {
		return err
	}
	task.RemotePollSeconds = request.PollSeconds
	tasks, err := service.store.Tasks(service.ctx)
	if err != nil {
		return err
	}
	for _, existing := range tasks {
		if existing.ID != request.ID && strings.EqualFold(request.Name, existing.Name) {
			return errors.New("任务名称已存在，请使用其他名称")
		}
	}
	if request.ID != "" {
		for _, existing := range tasks {
			if existing.ID == request.ID && existing.Draft {
				task.ID = existing.ID
				task.CreatedAt = existing.CreatedAt
			}
		}
		if task.ID != request.ID {
			return errors.New("仅可修改已有的任务草稿")
		}
	}
	if err := service.validateRoots(task, tasks); err != nil {
		return err
	}
	if request.RemoteName == "" {
		if err := service.store.SaveTask(service.ctx, task); err != nil {
			return err
		}
		service.record("task", task.Name, "", "已保存任务草稿")
		return nil
	}
	if !request.ConfirmDeletes {
		return errors.New("请先确认双向同步也会同步删除操作")
	}
	remote, destination, err := service.directory(request.RemoteName, request.RemotePath)
	if err != nil {
		return err
	}
	task.Draft = false
	task.Enabled = true
	task.RemoteRoot = destination
	task.Provider = remote.Type
	task.ConfigPath = service.info.ConfigPath
	if err := service.validateRoots(task, tasks); err != nil {
		return err
	}
	client, closeClient, err := service.temporaryClient()
	if err != nil {
		return err
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(service.ctx, 30*time.Second)
	defer cancel()
	fs, err := client.FSInfo(ctx, destination)
	if err != nil {
		return err
	}
	if fs.Features.IsLocal {
		task.LocalRemote, err = localRoot(fs)
		if err != nil {
			return err
		}
		if err := service.validateRoots(task, tasks); err != nil {
			return err
		}
	}
	if request.CreateDirectory && strings.Trim(request.RemotePath, "/ ") != "" {
		if err := client.Mkdir(ctx, destination, ""); err != nil {
			return err
		}
	}
	if err := client.CheckDirectory(ctx, destination); err != nil {
		return err
	}
	if task.LocalRemote != "" {
		if err := syncer.CheckRoot(task.LocalRemote); err != nil {
			return err
		}
	}
	if err := task.BindDirectories(); err != nil {
		return err
	}
	if err := service.store.SaveTask(service.ctx, task); err != nil {
		return err
	}
	if err := service.startTask(task); err != nil {
		service.stopTask(task.ID)
		service.issue(task.ID, err)
		return nil
	}
	service.record("task", task.Name, "", "已开始双向同步")
	return nil
}

func localRoot(fs rclone.FSInfo) (string, error) {
	if !fs.Features.IsLocal {
		return "", errors.New("目标存储不再是本地目录")
	}
	location, err := rclone.NativeRoot(fs.Root)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(location) {
		return "", errors.New("无法确定本地目标的实际目录")
	}
	resolved, err := filepath.EvalSymlinks(location)
	if errors.Is(err, os.ErrNotExist) {
		parent, err := filepath.EvalSymlinks(filepath.Dir(location))
		if err != nil {
			return "", errors.New("请先创建目标的上级目录")
		}
		return filepath.Join(parent, filepath.Base(location)), nil
	}
	return resolved, err
}

func pathKey(value string) string {
	if actual, err := filepath.EvalSymlinks(value); err == nil {
		value = actual
	} else if parent, err := filepath.EvalSymlinks(filepath.Dir(value)); err == nil {
		value = filepath.Join(parent, filepath.Base(value))
	}
	value = filepath.ToSlash(filepath.Clean(value))
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		value = strings.ToLower(value)
	}
	return strings.TrimRight(value, "/")
}

func samePath(left, right string) bool {
	return pathKey(left) == pathKey(right)
}

func overlapKeys(left, right string) bool {
	return left == "" || right == "" || left == right || strings.HasPrefix(left, right+"/") || strings.HasPrefix(right, left+"/")
}

func (service *Service) validateRoots(task model.Task, tasks []model.Task) error {
	if task.LocalRemote != "" && overlapKeys(pathKey(task.LocalRoot), pathKey(task.LocalRemote)) {
		return errors.New("本地目录和目标目录不能相同或互相包含")
	}
	for _, root := range []string{task.LocalRoot, task.LocalRemote} {
		if root == "" {
			continue
		}
		if filepath.Dir(root) == root {
			return errors.New("不能直接同步磁盘根目录")
		}
		for _, protected := range []string{service.root, service.info.ConfigPath} {
			if protected != "" && overlapKeys(pathKey(root), pathKey(protected)) {
				return errors.New("同步目录不能包含应用数据或 Rclone 配置文件")
			}
		}
		for _, other := range tasks {
			if task.ID == other.ID || other.Draft {
				continue
			}
			for _, existing := range []string{other.LocalRoot, other.LocalRemote} {
				if existing != "" && overlapKeys(pathKey(root), pathKey(existing)) {
					return errors.New("与已有任务的本地目录重叠，请选择独立目录")
				}
			}
		}
	}
	if task.RemoteRoot != "" {
		for _, other := range tasks {
			if task.ID == other.ID || other.Draft {
				continue
			}
			name, location, _ := strings.Cut(task.RemoteRoot, ":")
			otherName, otherLocation, _ := strings.Cut(other.RemoteRoot, ":")
			if strings.EqualFold(name, otherName) && overlapKeys(strings.ToLower(strings.Trim(location, "/")), strings.ToLower(strings.Trim(otherLocation, "/"))) {
				return errors.New("远端目录与已有任务重叠")
			}
		}
	}
	return nil
}

func (service *Service) findTask(id string) (model.Task, error) {
	tasks, err := service.store.Tasks(service.ctx)
	if err != nil {
		return model.Task{}, err
	}
	for _, task := range tasks {
		if task.ID == id {
			return task, nil
		}
	}
	return model.Task{}, errors.New("任务不存在")
}

func (service *Service) SetEnabled(id string, enabled bool) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	task, err := service.findTask(id)
	if err != nil {
		return err
	}
	if task.Draft {
		return errors.New("请先完成草稿配置")
	}
	if enabled {
		if err := service.ready(); err != nil {
			return err
		}
		if service.runners[id] != nil {
			return nil
		}
		task.Enabled = true
		task.LastError = ""
		if err := service.store.SaveTask(service.ctx, task); err != nil {
			return err
		}
		if err := service.startTask(task); err != nil {
			service.stopTask(id)
			task.Enabled = false
			if saveErr := service.store.SaveTask(service.ctx, task); saveErr != nil {
				return saveErr
			}
			service.issue(id, err)
			return err
		}
		service.record("task", task.Name, "", "已恢复自动同步")
	} else {
		service.stopTask(id)
		task, err = service.findTask(id)
		if err != nil {
			return err
		}
		task.Enabled = false
		if err := service.store.SaveTask(service.ctx, task); err != nil {
			return err
		}
		service.record("task", task.Name, "", "已暂停自动同步")
	}
	return nil
}

func (service *Service) EditTask(id, name string, seconds int) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 80 || name == "" {
		return errors.New("请输入 1 到 80 个字符的任务名称")
	}
	if seconds < 5 || seconds > 3600 {
		return errors.New("远端检查间隔应在 5 到 3600 秒之间")
	}
	tasks, err := service.store.Tasks(service.ctx)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if task.ID != id && strings.EqualFold(task.Name, name) {
			return errors.New("任务名称已存在")
		}
	}
	if _, err := service.findTask(id); err != nil {
		return err
	}
	service.stopTask(id)
	task, err := service.findTask(id)
	if err != nil {
		return err
	}
	task.Name = name
	task.RemotePollSeconds = seconds
	if err := service.store.SaveTask(service.ctx, task); err != nil {
		service.resume()
		return err
	}
	service.resume()
	service.record("task", name, "", "已更新任务设置")
	return nil
}

func (service *Service) DeleteTask(id string) error {
	service.ops.Lock()
	defer service.ops.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	task, err := service.findTask(id)
	if err != nil {
		return err
	}
	service.stopTask(id)
	if err := service.store.DeleteTask(service.ctx, id); err != nil {
		return err
	}
	service.record("task", task.Name, "", "已移除任务，保留两端文件")
	return nil
}
