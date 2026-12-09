//go:build windows

package usecase

import (
	"os/exec"
	"syscall"
)

func configureIDEACommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
