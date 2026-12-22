//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const unitPath = "/etc/systemd/system/jarvis-support-host.service"
const plistPath = "/Library/LaunchDaemons/" + serviceLabel + ".plist"

func isAdmin() bool { return os.Geteuid() == 0 }

// relaunchElevated runs this same program again with the OS's own administrator prompt.
func relaunchElevated(args []string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		parts := []string{quoteShell(exe)}
		for _, a := range args {
			parts = append(parts, quoteShell(a))
		}
		script := `do shell script "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(strings.Join(parts, " ")) + `" with administrator privileges`
		cmd = exec.Command("osascript", "-e", script)
	} else {
		cmd = exec.Command("pkexec", append([]string{exe}, args...)...)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "not installed:", err)
		return 1
	}
	return 0
}

func quoteShell(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func installService(s serviceSpec) error {
	if err := copySelf(s.Exe); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Home, 0o700); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		if err := os.WriteFile(plistPath, []byte(launchdPlist(s)), 0o644); err != nil {
			return err
		}
		_ = exec.Command("launchctl", "bootout", "system/"+serviceLabel).Run()
		return run1("launchctl", "bootstrap", "system", plistPath)
	}
	if err := os.WriteFile(unitPath, []byte(systemdUnit(s)), 0o644); err != nil {
		return err
	}
	if err := run1("systemctl", "daemon-reload"); err != nil {
		return err
	}
	return run1("systemctl", "enable", "--now", "jarvis-support-host.service")
}

func uninstallService(s serviceSpec) error {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("launchctl", "bootout", "system/"+serviceLabel).Run()
		_ = removeFile(plistPath)
	} else {
		_ = exec.Command("systemctl", "disable", "--now", "jarvis-support-host.service").Run()
		_ = removeFile(unitPath)
		_ = exec.Command("systemctl", "daemon-reload").Run()
	}
	_ = os.RemoveAll(filepath.Dir(s.Exe))
	return nil // the service's config folder (its pass and logs) is kept; delete it by hand to forget the host
}

func serviceStatus() int {
	if runtime.GOOS == "darwin" {
		if exec.Command("launchctl", "print", "system/"+serviceLabel).Run() == nil {
			fmt.Println("service: installed and loaded")
			return 0
		}
	} else if out, _ := exec.Command("systemctl", "is-active", "jarvis-support-host.service").Output(); strings.TrimSpace(string(out)) == "active" {
		fmt.Println("service: running")
		return 0
	}
	fmt.Println("service: not running")
	return 1
}
