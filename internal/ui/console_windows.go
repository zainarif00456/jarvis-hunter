//go:build windows

package ui

import (
	"os"
	"syscall"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	user32           = syscall.NewLazyDLL("user32.dll")
	getConsoleWindow = kernel32.NewProc("GetConsoleWindow")
	showWindow       = user32.NewProc("ShowWindow")
)

func setConsole(visible bool) string {
	hwnd, _, _ := getConsoleWindow.Call()
	if hwnd == 0 {
		return "no console window to change"
	}
	cmd := uintptr(0) // SW_HIDE
	if visible {
		cmd = 5 // SW_SHOW
	}
	showWindow.Call(hwnd, cmd)
	return "console window " + map[bool]string{true: "shown", false: "hidden"}[visible]
}

// AttachParentConsole lets the windowless build (-H=windowsgui) still talk to the terminal that
// started it, so `jarvis-host version`, `setup` and `--help` print there. Started from an icon or at
// login there is no parent console and this does nothing: no window ever appears.
func AttachParentConsole() {
	attach := kernel32.NewProc("AttachConsole")
	if r, _, _ := attach.Call(^uintptr(0)); r == 0 { // ATTACH_PARENT_PROCESS
		return
	}
	if out, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = out, out
	}
	if in, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
		os.Stdin = in
	}
}
