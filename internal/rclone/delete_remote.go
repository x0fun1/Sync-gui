package rclone

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func (options Options) DeleteRemote(ctx context.Context, target RemoteInfo) error {
	if target.Source != "file" || target.Name == "" || target.Type == "" {
		return errors.New("仅可删除配置文件中的连接")
	}
	edit, err := stageConfig(ctx, options)
	if err != nil {
		return err
	}
	defer edit.Close()
	options.ConfigPath = edit.staged
	remotes, err := options.listRemotes(ctx)
	if err != nil {
		return err
	}
	index := slices.Index(remotes, target)
	if index < 0 {
		return errors.New("存储连接已变更，请重新检测配置后再试")
	}
	remaining := slices.Delete(remotes, index, index+1)
	allowEmpty := true
	for _, remote := range remaining {
		if strings.EqualFold(target.Name, remote.Name) {
			return errors.New("存在同名或仅大小写不同的连接，请先检查 Rclone 配置")
		}
		if remote.Source == "file" {
			allowEmpty = false
		}
		if err := edit.client.checkReference(ctx, remote, target.Name); err != nil {
			return err
		}
	}
	if _, err := edit.client.call(ctx, "config/delete", map[string]string{"name": target.Name}); err != nil {
		return errors.New("无法删除此连接，原配置已保留")
	}
	after, err := options.listRemotes(ctx)
	if err != nil || !slices.Equal(remaining, after) {
		return errors.New("未能确认只移除了指定连接，原配置已保留")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return edit.commit(allowEmpty)
}

func (client *Client) checkReference(ctx context.Context, remote RemoteInfo, name string) error {
	switch remote.Type {
	case "alias", "archive", "cache", "chunker", "combine", "compress", "crypt", "hasher", "union":
	default:
		return nil
	}
	var fields struct{ Remote, Upstreams, Remotes string }
	if remote.Source == "file" {
		body, err := client.call(ctx, "config/get", map[string]string{"name": remote.Name})
		if err != nil || json.Unmarshal(body, &fields) != nil {
			return errors.New("无法检查连接引用，已取消删除")
		}
	}
	prefix := "RCLONE_CONFIG_" + strings.ToUpper(remote.Name) + "_"
	for _, setting := range client.command.Env {
		key, value, _ := strings.Cut(setting, "=")
		switch strings.ToUpper(key) {
		case prefix + "REMOTE":
			fields.Remote = value
		case prefix + "UPSTREAMS":
			fields.Upstreams = value
		case prefix + "REMOTES":
			fields.Remotes = value
		}
	}
	referenced := func(value string) bool {
		first, _, _ := strings.Cut(value, ":")
		base, _, _ := strings.Cut(first, ",")
		return strings.EqualFold(base, name) && strings.Contains(value, ":")
	}
	inUse := fmt.Errorf("连接“%s”仍引用此连接，请先修改或移除引用", remote.Name)
	if referenced(fields.Remote) {
		return inUse
	}
	for _, value := range []string{fields.Upstreams, fields.Remotes} {
		if value == "" {
			continue
		}
		parser := csv.NewReader(strings.NewReader(value))
		parser.Comma = ' '
		parser.LazyQuotes = true
		items, err := parser.Read()
		if err != nil {
			return errors.New("无法检查组合连接的引用，已取消删除")
		}
		for _, entry := range items {
			if remote.Type == "combine" {
				_, entry, _ = strings.Cut(entry, "=")
			}
			if referenced(entry) {
				return inUse
			}
		}
	}
	return nil
}
