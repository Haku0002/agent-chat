//go:build windows

package hub

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func hideWindowAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
}
