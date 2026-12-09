//go:build !windows

package llmstat

import "os/exec"

func configureAgyQuotaCommand(cmd *exec.Cmd) {}
