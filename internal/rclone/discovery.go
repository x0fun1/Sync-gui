package rclone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type RemoteInfo struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Source string `json:"source"`
}

type Installation struct {
	Binary          string       `json:"binary"`
	ConfigPath      string       `json:"configPath"`
	Version         string       `json:"version"`
	DownloadVersion string       `json:"downloadVersion"`
	Remotes         []RemoteInfo `json:"remotes"`
	Issue           string       `json:"issue"`
}

func (info Installation) Remote(name string) (RemoteInfo, bool) {
	for _, remote := range info.Remotes {
		if remote.Name == name {
			return remote, true
		}
	}
	return RemoteInfo{}, false
}

type Provider struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func Probe(ctx context.Context, root string, options Options) Installation {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info := Installation{Binary: FindBinary(root, options.Binary), ConfigPath: options.ConfigPath, DownloadVersion: DownloadVersion, Remotes: []RemoteInfo{}}
	if info.Binary == "" {
		info.Binary, _ = exec.LookPath("rclone")
	}
	if !ValidBinary(info.Binary) {
		info.Binary = ""
		info.Issue = "未找到 Rclone，请下载安装或选择已有程序"
		return info
	}
	options.Binary = info.Binary
	output, err := options.command(ctx, "version").Output()
	if err != nil || !strings.HasPrefix(string(output), "rclone v") {
		info.Issue = "无法运行所选程序，请确认它是适用于当前系统的 Rclone"
		return info
	}
	info.Version = strings.Fields(string(output))[1]
	if info.ConfigPath == "" {
		location, err := options.command(ctx, "config", "file").Output()
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(location)), "\n")
			info.ConfigPath = strings.TrimSpace(lines[len(lines)-1])
		}
	}
	if !filepath.IsAbs(info.ConfigPath) {
		info.Issue = "无法确定 Rclone 配置文件位置，请选择配置文件"
		return info
	}
	if stat, err := os.Stat(info.ConfigPath); (err != nil && !errors.Is(err, os.ErrNotExist)) || (err == nil && !stat.Mode().IsRegular()) {
		info.Issue = "无法访问 Rclone 配置文件，请检查路径和权限"
		return info
	}
	options.ConfigPath = info.ConfigPath
	info.Remotes, err = options.listRemotes(ctx)
	if err != nil {
		info.Issue = err.Error()
		info.Remotes = []RemoteInfo{}
	}
	return info
}

func (options Options) listRemotes(ctx context.Context) ([]RemoteInfo, error) {
	var remotes []RemoteInfo
	list, err := options.command(ctx, "listremotes", "--json").Output()
	if err != nil || json.Unmarshal(list, &remotes) != nil {
		return nil, errors.New("无法读取存储连接，请检查配置、解锁加密文件或升级 Rclone")
	}
	sort.Slice(remotes, func(left, right int) bool { return remotes[left].Name < remotes[right].Name })
	return remotes, nil
}

func (options Options) Providers(ctx context.Context) ([]Provider, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := options.command(ctx, "config", "providers").Output()
	var providers []Provider
	if err != nil || json.Unmarshal(output, &providers) != nil || len(providers) == 0 {
		return nil, errors.New("无法读取 Rclone 服务商列表，请检查版本和配置")
	}
	sort.Slice(providers, func(left, right int) bool { return providers[left].Name < providers[right].Name })
	return providers, nil
}

type FSInfo struct {
	Name     string
	Root     string
	Hashes   []string
	Features struct {
		IsLocal  bool
		SlowHash bool
	}
}

type hashSupport struct {
	algorithm string
	fast      bool
}

func (info FSInfo) hashing() hashSupport {
	for _, name := range []string{"md5", "sha1", "sha256"} {
		for _, supported := range info.Hashes {
			if strings.EqualFold(strings.ReplaceAll(supported, "-", ""), name) {
				return hashSupport{algorithm: name, fast: !info.Features.IsLocal && !info.Features.SlowHash}
			}
		}
	}
	return hashSupport{}
}

func (client *Client) FSInfo(ctx context.Context, remote string) (FSInfo, error) {
	root, _, err := client.resolve(remote, "")
	if err != nil {
		return FSInfo{}, err
	}
	if session := client.pikpak[root]; session != nil {
		return session.prepare(ctx, client, root)
	}
	return client.fsInfo(ctx, root)
}

func (client *Client) fsInfo(ctx context.Context, root string) (FSInfo, error) {
	var result FSInfo
	data, err := client.call(ctx, "operations/fsinfo", map[string]any{"fs": root})
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(data, &result); err != nil || result.Name == "" {
		return result, errors.New("无法识别远端存储类型")
	}
	client.hashes.Store(root, result.hashing())
	return result, nil
}

func (client *Client) CheckDirectory(ctx context.Context, remote string) error {
	entry, err := client.Stat(ctx, remote, "")
	if err != nil {
		return fmt.Errorf("检查远端目录失败: %w", err)
	}
	if !entry.IsDir {
		return errors.New("请选择远端目录，不能使用单个文件")
	}
	return nil
}
