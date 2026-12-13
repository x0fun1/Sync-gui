//go:build !windows && !darwin

package autostart

import "errors"

func platformEntry() (registration, error) {
	return nil, errors.New("当前系统暂不支持自动启动")
}
