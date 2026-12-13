package rclone

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Example struct {
	Value string `json:"value"`
	Help  string `json:"help"`
}

type Question struct {
	Name       string    `json:"name"`
	Help       string    `json:"help"`
	DefaultStr string    `json:"defaultStr"`
	Examples   []Example `json:"examples"`
	Type       string    `json:"type"`
	Required   bool      `json:"required"`
	Exclusive  bool      `json:"exclusive"`
	IsPassword bool      `json:"isPassword"`
	Sensitive  bool      `json:"sensitive"`
}

type AuthStep struct {
	Question *Question `json:"question"`
	Issue    string    `json:"issue"`
	Done     bool      `json:"done"`
}

type Wizard struct {
	client                *Client
	dir, source, staged   string
	fingerprint           [32]byte
	existed               bool
	name, provider, state string
	reconnect             bool
	question              *Question
	complete              bool
}

var safeName = regexp.MustCompile(`^[\pL\pN_][\pL\pN_. -]{1,63}$`)

func NewWizard(ctx context.Context, options Options, name, provider string, reconnect bool) (*Wizard, error) {
	if !safeName.MatchString(name) || strings.TrimSpace(name) != name || strings.HasSuffix(name, ".") {
		return nil, errors.New("连接名需要 2 至 64 个字符，可用中英文、数字、空格、点、连字符和下划线")
	}
	if !filepath.IsAbs(options.ConfigPath) || provider == "" {
		return nil, errors.New("请选择 Rclone 配置文件和服务商")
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
	wizard := &Wizard{dir: dir, source: target, staged: filepath.Join(dir, "rclone.conf"), name: name, provider: provider, reconnect: reconnect}
	success := false
	defer func() {
		if !success {
			wizard.Close()
		}
	}()
	original, exists, err := readConfig(target)
	if err != nil {
		return nil, err
	}
	wizard.fingerprint = sha256.Sum256(original)
	wizard.existed = exists
	if exists {
		if err := os.WriteFile(wizard.staged, original, 0600); err != nil {
			return nil, err
		}
	}
	options.ConfigPath = wizard.staged
	wizard.client, err = Start(ctx, options)
	if err != nil {
		return nil, err
	}
	raw, err := wizard.client.call(ctx, "config/listremotes", map[string]any{})
	if err != nil {
		return nil, err
	}
	var found struct{ Remotes []string }
	if err = json.Unmarshal(raw, &found); err != nil {
		return nil, err
	}
	existing := false
	for _, remote := range found.Remotes {
		if strings.EqualFold(remote, name) {
			if !reconnect || name != remote {
				return nil, errors.New("连接名已存在，请另选名称")
			}
			existing = true
		}
	}
	if reconnect && !existing {
		return nil, errors.New("连接不存在，无法重新授权")
	}
	success = true
	return wizard, nil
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

func (wizard *Wizard) Next(ctx context.Context, answer string) (AuthStep, error) {
	if wizard.complete {
		return AuthStep{}, errors.New("此认证会话已结束")
	}
	options := map[string]any{"nonInteractive": true, "all": !wizard.reconnect}
	args := map[string]any{"name": wizard.name, "parameters": map[string]string{}, "opt": options}
	method := "config/update"
	if wizard.state != "" {
		if wizard.question == nil {
			return AuthStep{}, errors.New("认证状态无效，请重试")
		}
		if answer == "" {
			answer = wizard.question.DefaultStr
		}
		if answer == "" && wizard.question.Required {
			return AuthStep{Question: wizard.question, Issue: "此项必填"}, nil
		}
		options["continue"] = true
		options["state"] = wizard.state
		options["result"] = answer
	} else if !wizard.reconnect {
		method = "config/create"
		args["type"] = wizard.provider
	}
	body, err := wizard.client.call(ctx, method, args)
	if err != nil {
		return AuthStep{}, fmt.Errorf("配置连接失败: %w", err)
	}
	var reply struct {
		State  string
		Option *Question
		Error  string
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return AuthStep{}, errors.New("无法解析认证问题，请更新 Rclone")
	}
	if reply.State == "" && reply.Error == "" && reply.Option == nil {
		wizard.complete = true
		return AuthStep{Done: true}, nil
	}
	if reply.Option == nil || reply.State == "" {
		return AuthStep{}, errors.New("认证未完成，请检查账号和所选服务商")
	}
	wizard.state = reply.State
	wizard.question = reply.Option
	if reply.Option.IsPassword || reply.Option.Sensitive {
		reply.Option.DefaultStr = ""
	}
	result := AuthStep{Question: reply.Option}
	if reply.Error != "" {
		result.Issue = "Rclone 未接受上一步的输入，请检查后重试"
	}
	return result, nil
}

func (wizard *Wizard) AuthURL(ctx context.Context) (string, error) {
	body, err := wizard.client.call(ctx, "config/oauthstatus", map[string]any{})
	if err != nil {
		return "", err
	}
	var status struct{ AuthURL string }
	if json.Unmarshal(body, &status) == nil {
		target, err := url.Parse(status.AuthURL)
		if err == nil && target.Scheme == "http" && target.Hostname() == "127.0.0.1" && target.Port() != "" && target.User == nil && target.Path == "/auth" {
			return target.String(), nil
		}
	}
	return "", errors.New("Rclone 还没有开启浏览器授权，请稍后重试")
}

func (wizard *Wizard) Commit() error {
	if !wizard.complete {
		return errors.New("认证尚未完成")
	}
	if err := wizard.client.Close(); err != nil {
		return err
	}
	original, exists, err := readConfig(wizard.source)
	if err != nil {
		return err
	}
	if exists != wizard.existed || sha256.Sum256(original) != wizard.fingerprint {
		return errors.New("认证期间原配置已被其他程序修改，为避免覆盖，请重新连接")
	}
	staged, err := os.Lstat(wizard.staged)
	if err != nil || !staged.Mode().IsRegular() || staged.Size() == 0 {
		return errors.New("Rclone 未生成有效的配置文件")
	}
	if err := os.Chmod(wizard.staged, 0600); err != nil {
		return err
	}
	return os.Rename(wizard.staged, wizard.source)
}

func (wizard *Wizard) Close() {
	if wizard.client != nil {
		_ = wizard.client.Close()
	}
	if wizard.dir != "" {
		_ = os.RemoveAll(wizard.dir)
	}
}
