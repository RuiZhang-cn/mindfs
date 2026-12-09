//go:build !windows

package notifyscript

import "os/exec"

func configureNotifyCommand(cmd *exec.Cmd) {}
