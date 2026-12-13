package rclone

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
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
	HasDefault bool      `json:"hasDefault"`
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
	*configEdit
	name, provider, state string
	reconnect             bool
	question              *Question
	defaultAnswer         string
	complete              bool
}

var safeName = regexp.MustCompile(`^[\pL\pN_][\pL\pN_. -]{1,63}$`)

func NewWizard(ctx context.Context, options Options, name, provider string, reconnect bool) (*Wizard, error) {
	if !safeName.MatchString(name) || strings.TrimSpace(name) != name || strings.HasSuffix(name, ".") {
		return nil, errors.New("连接名需要 2 至 64 个字符，可用中英文、数字、空格、点、连字符和下划线")
	}
	if provider == "" {
		return nil, errors.New("请选择 Rclone 配置文件和服务商")
	}
	edit, err := stageConfig(ctx, options)
	if err != nil {
		return nil, err
	}
	wizard := &Wizard{configEdit: edit, name: name, provider: provider, reconnect: reconnect}
	success := false
	defer func() {
		if !success {
			wizard.Close()
		}
	}()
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
			answer = wizard.defaultAnswer
		} else if wizard.question.IsPassword {
			encoded, err := wizard.client.obscure(ctx, answer)
			if err != nil {
				return AuthStep{}, err
			}
			answer = encoded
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
		return AuthStep{}, err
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
		if reply.Error != "" {
			return AuthStep{}, errors.New(authIssue(reply.Error))
		}
		return AuthStep{}, errors.New("认证未完成，请检查账号和所选服务商")
	}
	wizard.state = reply.State
	wizard.question = reply.Option
	wizard.defaultAnswer = reply.Option.DefaultStr
	reply.Option.HasDefault = wizard.defaultAnswer != ""
	if reply.Option.IsPassword || reply.Option.Sensitive {
		reply.Option.DefaultStr = ""
	}
	result := AuthStep{Question: reply.Option}
	if reply.Error != "" {
		result.Issue = authIssue(reply.Error)
	}
	return result, nil
}

func (client *Client) obscure(ctx context.Context, clear string) (string, error) {
	body, err := client.call(ctx, "core/obscure", map[string]string{"clear": clear})
	var result struct{ Obscured string }
	if err != nil || json.Unmarshal(body, &result) != nil || result.Obscured == "" || result.Obscured == clear {
		return "", errors.New("无法处理密码，请检查 Rclone 版本后重试")
	}
	return result.Obscured, nil
}

func authIssue(reason string) string {
	message := strings.ToLower(reason)
	contains := func(parts ...string) bool {
		for _, part := range parts {
			if strings.Contains(message, part) {
				return true
			}
		}
		return false
	}
	switch {
	case contains("failed to decode password", "did you obscure", "deobscure"):
		return "Rclone 无法解析保存的密码，请重新输入登录密码"
	case contains("http 407", "status 407", "proxy authentication required"):
		return "代理认证失败，请检查代理用户名和密码"
	case contains("proxy", "socks"):
		return "无法通过代理连接登录服务，请检查代理设置"
	case contains("certificate", "x509:", "tls handshake"):
		return "无法建立安全连接，请检查系统时间、证书或代理设置"
	case contains("timeout", "deadline exceeded", "dial tcp", "connection refused", "connection reset", "no such host", "network is unreachable"):
		return "无法连接登录服务，请检查网络和代理设置"
	case contains("too many requests", "rate limit", "too_many", "429"):
		return "登录请求过于频繁，请稍后再试"
	case contains("bad gateway", "service unavailable", "gateway timeout", "502 bad", "503 service"):
		return "登录服务暂时不可用，请稍后重试"
	case contains("captcha_invalid", "captcha_required", "verification_required", "verification code", "captcha token", "two-factor"):
		return "登录验证未通过，请先在服务商官网或客户端完成安全验证，再重试"
	case contains("access_denied", "access denied", "403", "forbidden"):
		return "服务商拒绝授权，请检查账号权限和访问限制"
	case contains("invalid_credentials", "invalid password", "invalid_password", "password_invalid", "wrong_password", "user_password", "username/password"):
		return "登录失败，请核对账号和密码，或在服务商客户端检查登录限制"
	case contains("address already in use", "only one usage of each socket address"):
		return "授权回调端口已被占用，请结束其他授权后重试"
	case contains("oauth", "token", "invalid_client", "invalid_grant", "unauthorized", "401"):
		return "授权未完成，请检查客户端配置并重新授权"
	default:
		return "Rclone 未能完成认证，请核对服务商配置后重试"
	}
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
	return "", errors.New("浏览器授权尚未启动，请稍后重试")
}

func (wizard *Wizard) Commit() error {
	if !wizard.complete {
		return errors.New("认证尚未完成")
	}
	return wizard.commit(false)
}
