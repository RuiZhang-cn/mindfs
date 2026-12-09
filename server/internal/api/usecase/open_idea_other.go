//go:build !windows

package usecase

import "os/exec"

func configureIDEACommand(_ *exec.Cmd) {}
