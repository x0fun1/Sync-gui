//go:build !windows && !darwin

package syncer

import (
	"os"
	"syscall"
)

func changeHint(_ string, info os.FileInfo) (uint64, int64) {
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Ino, stat.Ctim.Nano()
}
