//go:build !windows

package githubimport

import "os/exec"

func configureGitCloneCommand(cmd *exec.Cmd) {}
