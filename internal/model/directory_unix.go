//go:build !windows

package model

import (
	"fmt"
	"os"
	"syscall"
)

func fileID(_ string, info os.FileInfo) (string, error) {
	data := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x:%x", data.Dev, data.Ino), nil
}
