package rclone

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type configEdit struct {
	client              *Client
	dir, source, staged string
	fingerprint         [32]byte
	existed             bool
}

func stageConfig(ctx context.Context, options Options) (*configEdit, error) {
	if !filepath.IsAbs(options.ConfigPath) {
		return nil, errors.New("请选择 Rclone 配置文件")
	}
	target := options.ConfigPath
	if actual, err := filepath.EvalSymlinks(target); err == nil {
		target = actual
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, ".rclone-sync-auth-*")
	if err != nil {
		return nil, err
	}
	edit := &configEdit{dir: dir, source: target, staged: filepath.Join(dir, "rclone.conf")}
	success := false
	defer func() {
		if !success {
			edit.Close()
		}
	}()
	original, exists, err := readConfig(target)
	if err != nil {
		return nil, err
	}
	edit.fingerprint = sha256.Sum256(original)
	edit.existed = exists
	if exists {
		if err := os.WriteFile(edit.staged, original, 0600); err != nil {
			return nil, err
		}
	}
	options.ConfigPath = edit.staged
	edit.client, err = Start(ctx, options)
	if err != nil {
		return nil, err
	}
	success = true
	return edit, nil
}

func readConfig(location string) ([]byte, bool, error) {
	file, err := os.Open(location)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return nil, false, errors.New("配置文件读取失败或超过 16 MiB")
	}
	return data, true, nil
}

func (edit *configEdit) commit(allowEmpty bool) error {
	if err := edit.client.Close(); err != nil {
		return err
	}
	original, exists, err := readConfig(edit.source)
	if err != nil {
		return err
	}
	if exists != edit.existed || sha256.Sum256(original) != edit.fingerprint {
		return errors.New("配置文件已被其他程序修改，未覆盖原文件，请重新检测后重试")
	}
	staged, err := os.Lstat(edit.staged)
	if err != nil || !staged.Mode().IsRegular() || (!allowEmpty && staged.Size() == 0) {
		return errors.New("未生成有效的 Rclone 配置文件")
	}
	if err := os.Chmod(edit.staged, 0600); err != nil {
		return err
	}
	return os.Rename(edit.staged, edit.source)
}

func (edit *configEdit) Close() {
	if edit.client != nil {
		_ = edit.client.Close()
	}
	if edit.dir != "" {
		_ = os.RemoveAll(edit.dir)
	}
}
