//go:build !windows

package ops

import (
	"os"
	"os/exec"
	"syscall"
)

// detachSupervisor makes the supervisor its own session, so it survives the host app.
func detachSupervisor(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func signalTree(pid int, sig string) error {
	s := map[string]syscall.Signal{"INT": syscall.SIGINT, "TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL}[sig]
	return syscall.Kill(-pid, s) // the job runs in its own process group
}

func exitInfo(ps *os.ProcessState) (code int, sig string) {
	if ps == nil {
		return -1, ""
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -1, map[syscall.Signal]string{syscall.SIGINT: "INT", syscall.SIGTERM: "TERM", syscall.SIGKILL: "KILL"}[ws.Signal()]
	}
	return ps.ExitCode(), ""
}
