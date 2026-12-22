//go:build linux

package perms

import (
	"os"
	"os/exec"
)

func platform() []Item {
	session := os.Getenv("XDG_SESSION_TYPE")
	screen := Item{ID: "screen", Name: "Screen capture", Why: "screenshots and live screen view", Status: Granted}
	input := Item{ID: "input", Name: "Keyboard and mouse control", Why: "driving this computer by hand from Jarvis", Status: Granted}
	switch session {
	case "wayland":
		screen.Status, screen.Fix = OnUse, "Wayland asks once per session through a system dialog; choose Allow"
		input.Status = Missing
		if f, err := os.OpenFile("/dev/uinput", os.O_WRONLY, 0); err == nil {
			f.Close()
			input.Status = Granted
		} else {
			input.Fix = "Wayland blocks synthetic input: allow /dev/uinput for your user (add yourself to the input group, or a udev rule)"
		}
	case "x11":
		if _, err := exec.LookPath("xdotool"); err != nil {
			input.Status, input.Fix = OnUse, "uses the X11 XTEST extension (built in); xdotool is optional"
		}
	default:
		screen.Status, input.Status = Unknown, Unknown
		screen.Fix = "no graphical session found (headless or over ssh): screen and input features need a desktop session"
	}
	return []Item{screen, input}
}
