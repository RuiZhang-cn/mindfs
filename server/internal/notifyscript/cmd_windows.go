//go:build windows

package notifyscript

import (
	"os/exec"
	"syscall"
)

func configureNotifyCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
}
