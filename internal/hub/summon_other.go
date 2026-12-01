//go:build !windows

package hub

import "os/exec"

func hideWindowAttr(cmd *exec.Cmd) {}
