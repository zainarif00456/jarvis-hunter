//go:build darwin

package perms

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/ebitengine/purego"
)

const (
	cg = "/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics"
	as = "/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices"
)

// ask calls a "() -> bool" system function (no cgo: purego). ok is false if it could not be called.
func ask(lib, fn string) (res bool, ok bool) {
	defer func() {
		if recover() != nil {
			res, ok = false, false
		}
	}()
	h, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return false, false
	}
	var f func() bool
	purego.RegisterLibFunc(&f, h, fn)
	return f(), true
}

func state(granted, ok bool) string {
	switch {
	case !ok:
		return Unknown
	case granted:
		return Granted
	}
	return Missing
}

func platform() []Item {
	sr, srOK := ask(cg, "CGPreflightScreenCaptureAccess")
	ax, axOK := ask(as, "AXIsProcessTrusted")
	fda := Granted
	home, _ := os.UserHomeDir()
	if _, err := os.ReadDir(filepath.Join(home, "Library", "Safari")); err != nil && os.IsPermission(err) {
		fda = Missing
	}
	return []Item{
		{ID: "screen_recording", Name: "Screen Recording", Why: "screenshots and the live screen view", Status: state(sr, srOK),
			Fix: "System Settings > Privacy & Security > Screen & System Audio Recording > turn on Jarvis Support Host, then reopen the app"},
		{ID: "accessibility", Name: "Accessibility", Why: "moving the mouse and typing for you (remote control)", Status: state(ax, axOK),
			Fix: "System Settings > Privacy & Security > Accessibility > turn on Jarvis Support Host"},
		{ID: "full_disk_access", Name: "Full Disk Access", Why: "reading and moving files in protected folders (Desktop, Documents, Mail, Safari)", Status: fda,
			Fix: "System Settings > Privacy & Security > Full Disk Access > turn on Jarvis Support Host"},
		{ID: "automation", Name: "Automation", Why: "opening and closing apps on request", Status: OnUse,
			Fix: "macOS asks the first time; choose OK"},
		{ID: "camera", Name: "Camera", Why: "camera relay, only if you use it", Status: OnUse, Fix: "macOS asks the first time; choose OK"},
	}
}

// Request asks macOS to show its own permission prompt for screen recording and opens the
// Accessibility pane. It only asks; the person still has to say yes.
func Request() {
	if h, err := purego.Dlopen(cg, purego.RTLD_NOW|purego.RTLD_GLOBAL); err == nil {
		func() {
			defer func() { _ = recover() }()
			var f func() bool
			purego.RegisterLibFunc(&f, h, "CGRequestScreenCaptureAccess")
			f()
		}()
	}
	_ = exec.Command("open", "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility").Start()
}
