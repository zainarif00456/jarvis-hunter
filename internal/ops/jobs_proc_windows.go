//go:build windows

package ops

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// detachSupervisor: DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW, so it survives
// the host app and never shows a window.
func detachSupervisor(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | 0x00000200 | 0x08000000, HideWindow: true}
}

func signalTree(pid int, sig string) error {
	args := []string{"/T", "/PID", strconv.Itoa(pid)}
	if sig != "INT" {
		args = append([]string{"/F"}, args...)
	}
	c := exec.Command("taskkill", args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return c.Run()
}

func exitInfo(ps *os.ProcessState) (int, string) {
	if ps == nil {
		return -1, ""
	}
	return ps.ExitCode(), ""
}
