//go:build windows

package llmstat

import (
	"os/exec"
	"syscall"
)

const (
	windowsAgyCreateNewProcessGroup  = uint32(0x00000200)
	windowsAgyCreateDefaultErrorMode = uint32(0x04000000)
	windowsAgyCreateNoWindow         = uint32(0x08000000)
)

func configureAgyQuotaCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsAgyCreateNewProcessGroup | windowsAgyCreateDefaultErrorMode | windowsAgyCreateNoWindow,
	}
}
