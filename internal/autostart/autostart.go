// Package autostart manages the current user's optional Rclone Sync login item.
// The OS entry is the source of truth. Reading it never installs or repairs it.
package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const Argument = "--autostart"

func Background(args []string) bool {
	return len(args) == 1 && args[0] == Argument
}

type State struct {
	Enabled       bool `json:"enabled"`
	OtherLocation bool `json:"otherLocation"`
}

var (
	mu              sync.Mutex
	errUnrecognized = errors.New("同名启动项不属于 Rclone Sync，已保留原设置")
)

type registration interface {
	target() (string, error)
	install(exe string) error
	remove() error
}

func Read() (State, error)            { return current(nil) }
func Set(enabled bool) (State, error) { return current(&enabled) }

func current(change *bool) (State, error) {
	mu.Lock()
	defer mu.Unlock()
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) {
		return State{}, errors.New("无法确认当前程序的位置")
	}
	entry, err := platformEntry()
	if err != nil {
		return State{}, err
	}
	state, err := configure(entry, filepath.Clean(exe), change)
	if err != nil {
		return State{}, fmt.Errorf("无法访问开机启动项，%w", err)
	}
	return state, nil
}

func configure(entry registration, exe string, change *bool) (State, error) {
	read := func() (State, error) {
		target, err := entry.target()
		if err != nil || target == "" {
			return State{}, err
		}
		same := target == exe
		if runtime.GOOS == "windows" {
			same = strings.EqualFold(target, exe)
		}
		if !same && !strings.EqualFold(filepath.Base(target), "RcloneSync"+filepath.Ext(exe)) {
			return State{}, errUnrecognized
		}
		return State{Enabled: true, OtherLocation: !same}, nil
	}
	state, err := read()
	if err != nil || change == nil || state.Enabled == *change {
		return state, err
	}
	if *change {
		err = entry.install(exe)
	} else {
		err = entry.remove()
	}
	if err != nil {
		return State{}, err
	}
	result, err := read()
	if err == nil && (result.Enabled != *change || result.OtherLocation) {
		err = errors.New("系统未保存启动项，请检查登录项权限")
	}
	return result, err
}
