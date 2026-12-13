package rclone

import (
	"os/exec"
	"syscall"
)

func init() {
	prepareProcess = func(command *exec.Cmd) {
		command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	}
}
