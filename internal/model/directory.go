package model

import (
	"errors"
	"os"
)

func directoryID(root string) (string, error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("同步根目录不可用，已阻止传输和删除")
	}
	return fileID(root, info)
}

func (task *Task) BindDirectories() error {
	for _, dir := range []struct {
		path  string
		saved *string
	}{{task.LocalRoot, &task.LocalDirectoryID}, {task.LocalRemote, &task.RemoteDirectoryID}} {
		if dir.path == "" {
			continue
		}
		id, err := directoryID(dir.path)
		if err != nil {
			return err
		}
		if *dir.saved != "" && *dir.saved != id {
			return errors.New("同步根目录已被替换，已停止传输和删除。请恢复原目录，或移除任务后重新创建以安全合并")
		}
		*dir.saved = id
	}
	return nil
}

func (task Task) CheckDirectories() error {
	return task.BindDirectories()
}
