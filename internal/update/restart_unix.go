//go:build !windows

package update

import (
	"os"
	"syscall"
)

// Restart replaces this process with the program on disk (same pid, so launchd/systemd keep
// supervising it). It returns only if that failed.
func Restart(exe string, args []string) error {
	return syscall.Exec(exe, append([]string{exe}, args...), os.Environ())
}
