package autostart

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows/registry"
)

const (
	runKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName = "Rclone Sync"
)

type windowsEntry struct{ key string }

func platformEntry() (registration, error) { return windowsEntry{runKey}, nil }

func (entry windowsEntry) target() (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, entry.key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer key.Close()
	value, kind, err := key.GetStringValue(valueName)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	exe, ok := strings.CutPrefix(value, `"`)
	exe, tail := strings.CutSuffix(exe, `" `+Argument)
	if kind != registry.SZ || !ok || !tail || strings.Contains(exe, `"`) || !filepath.IsAbs(exe) {
		return "", errUnrecognized
	}
	return exe, nil
}

func (entry windowsEntry) install(exe string) error {
	command := `"` + exe + `" ` + Argument
	if len(utf16.Encode([]rune(command))) > 260 {
		return errors.New("程序路径过长，请移至较短的路径后再开启")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, entry.key, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(valueName, command)
}

func (entry windowsEntry) remove() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, entry.key, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer key.Close()
	err = key.DeleteValue(valueName)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}
