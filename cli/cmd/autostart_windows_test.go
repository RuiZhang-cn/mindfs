//go:build windows

package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigureAutoStartShellCommandSetsCreateNoWindow(t *testing.T) {
	cmd := exec.Command("powershell.exe", "-NoLogo", "-Command", "exit 0")
	configureAutoStartShellCommand(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil")
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("HideWindow = false, want true")
	}
	if cmd.SysProcAttr.CreationFlags&windowsCreateNoWindow == 0 {
		t.Fatalf("CreationFlags = 0x%x, want CREATE_NO_WINDOW bit set", cmd.SysProcAttr.CreationFlags)
	}
}

func TestAutoStartVBSContentAndPath(t *testing.T) {
	t.Setenv("APPDATA", `C:\Users\tester\AppData\Roaming`)
	gotPath, err := autoStartVBSPath(`C:\fallback\mindfs.log`)
	if err != nil {
		t.Fatalf("autoStartVBSPath() error = %v", err)
	}
	wantPath := filepath.Join(`C:\Users\tester\AppData\Roaming`, "mindfs", "notifications", "MindFSAutoStart.vbs")
	if gotPath != wantPath {
		t.Fatalf("autoStartVBSPath() = %q, want %q", gotPath, wantPath)
	}

	vbs := autoStartVBSContent(`C:\tool\mindfs.exe`, []string{"--internal-autostart", "--addr", "127.0.0.1:7331", "--notify-script", `C:\Program Files\MindFS\NotifyHidden.exe`})
	if !strings.Contains(vbs, `shell.Run cmd, 0, False`) {
		t.Fatalf("vbs missing hidden Run call: %s", vbs)
	}
	if !strings.Contains(vbs, `""C:\Program Files\MindFS\NotifyHidden.exe""`) {
		t.Fatalf("vbs missing doubled quotes for spaced arg: %s", vbs)
	}
}
