//go:build windows

package update

import (
	"os"
	"os/exec"
	"syscall"
)

// Restart starts the program on disk detached and ends this one.
func Restart(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | 0x00000200 | 0x08000000, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
