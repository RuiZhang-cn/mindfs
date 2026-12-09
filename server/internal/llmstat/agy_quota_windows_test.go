//go:build windows

package llmstat

import (
	"os/exec"
	"testing"
)

func TestConfigureAgyQuotaCommandSetsCreateNoWindow(t *testing.T) {
	cmd := exec.Command("python", "--version")
	configureAgyQuotaCommand(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil")
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("HideWindow = false, want true")
	}
	if cmd.SysProcAttr.CreationFlags&windowsAgyCreateNoWindow == 0 {
		t.Fatalf("CreationFlags = 0x%x, want CREATE_NO_WINDOW bit set", cmd.SysProcAttr.CreationFlags)
	}
}
