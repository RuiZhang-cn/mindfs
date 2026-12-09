//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureAutoStartShellCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsCreateNoWindow,
	}
}

func autoStartVBSPath(logPath string) (string, error) {
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
		return filepath.Join(appData, "mindfs", "notifications", "MindFSAutoStart.vbs"), nil
	}
	if strings.TrimSpace(logPath) != "" {
		return filepath.Join(filepath.Dir(logPath), "MindFSAutoStart.vbs"), nil
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, "mindfs", "notifications", "MindFSAutoStart.vbs"), nil
}

func autoStartVBSContent(exe string, args []string) string {
	commandLine := windowsCommandLine(append([]string{exe}, args...))
	escaped := strings.NewReplacer("\"", "\"\"", "\r", " ", "\n", " ").Replace(commandLine)
	return "' Windowless logon launcher for MindFS.\r\n" +
		"Option Explicit\r\n\r\n" +
		"Dim shell, cmd\r\n" +
		"Set shell = CreateObject(\"WScript.Shell\")\r\n" +
		"cmd = \"" + escaped + "\"\r\n" +
		"shell.Run cmd, 0, False\r\n"
}

func installPlatformAutoStart(exe string, args []string, logPath string) (string, error) {
	vbsPath, err := autoStartVBSPath(logPath)
	if err != nil {
		return "", fmt.Errorf("resolve Windows startup launcher path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(vbsPath), 0o755); err != nil {
		return "", fmt.Errorf("create Windows startup launcher directory: %w", err)
	}
	if err := os.WriteFile(vbsPath, []byte(autoStartVBSContent(exe, args)), 0o644); err != nil {
		return "", fmt.Errorf("write Windows startup launcher: %w", err)
	}

	command := windowsCommandLine([]string{"wscript.exe", "//B", "//NoLogo", vbsPath})
	reg := exec.Command("reg.exe", "add", `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, "/v", "MindFS", "/t", "REG_SZ", "/d", command, "/f")
	reg.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsCreateNoWindow,
	}
	if output, err := reg.CombinedOutput(); err != nil {
		return "", fmt.Errorf("register Windows startup item: %s", strings.TrimSpace(string(output)))
	}
	return `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\MindFS`, nil
}

func detectedPlatformShell() string {
	if shell := windowsParentShell(); shell != "" {
		return shell
	}
	if shell := strings.TrimSpace(os.Getenv("SHELL")); shell != "" {
		return shell
	}
	if shell := strings.TrimSpace(os.Getenv("COMSPEC")); shell != "" {
		return shell
	}
	return "cmd.exe"
}

func windowsParentShell() string {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return ""
	}
	parentPID := uint32(os.Getppid())
	for {
		if entry.ProcessID == parentPID {
			name := windows.UTF16ToString(entry.ExeFile[:])
			switch strings.ToLower(filepath.Base(name)) {
			case "powershell.exe", "pwsh.exe", "cmd.exe", "bash.exe", "zsh.exe", "fish.exe":
				if path, lookupErr := exec.LookPath(name); lookupErr == nil {
					return path
				}
				return name
			}
			return ""
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			return ""
		}
	}
}

func removePlatformAutoStart() error {
	reg := exec.Command("reg.exe", "delete", `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, "/v", "MindFS", "/f")
	reg.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsCreateNoWindow,
	}
	output, err := reg.CombinedOutput()
	if err != nil {
		text := strings.ToLower(string(output))
		if !strings.Contains(text, "unable to find") && !strings.Contains(text, "cannot find") {
			return fmt.Errorf("remove Windows startup item: %s", strings.TrimSpace(string(output)))
		}
	}
	if vbsPath, pathErr := autoStartVBSPath(""); pathErr == nil {
		if rmErr := os.Remove(vbsPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return fmt.Errorf("remove Windows startup launcher: %w", rmErr)
		}
	}
	return nil
}

func windowsCommandLine(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, syscall.EscapeArg(arg))
	}
	return strings.Join(quoted, " ")
}
