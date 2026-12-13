package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func platformEntry() (registration, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, errors.New("无法定位当前用户的主目录")
	}
	return macEntry{agentFile(filepath.Join(home, "Library", "LaunchAgents", label+".plist"))}, nil
}

type macEntry struct{ agentFile }

func (entry macEntry) install(exe string) error {
	var info unix.Statfs_t
	if err := unix.Statfs(exe, &info); err != nil {
		return err
	}
	if strings.Contains(exe, "/AppTranslocation/") || info.Flags&unix.MNT_RDONLY != 0 {
		return errors.New("请先把应用移至「应用程序」或其他固定位置，再打开并开启自启动")
	}
	return entry.agentFile.install(exe)
}
