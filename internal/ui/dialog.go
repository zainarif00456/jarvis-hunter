package ui

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// One-time setup dialogs (the server address, the permission checklist) and the optional toast.
// They exist for first-run setup only: nothing here appears while Jarvis is working.

// noDialogs is set for tests and unattended installs: nothing may ever open a window.
func noDialogs() bool { return os.Getenv("JARVIS_HOST_NO_DIALOGS") == "1" }

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	hide(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// Ask shows a one-line question and returns the answer (ok false if cancelled or no dialog tool).
func Ask(title, prompt string) (string, bool) {
	if noDialogs() {
		return "", false
	}
	switch runtime.GOOS {
	case "darwin":
		out, err := run("osascript", "-e", `text returned of (display dialog `+appleQuote(prompt)+` default answer "" with title `+appleQuote(title)+` buttons {"Cancel","OK"} default button "OK")`)
		return out, err == nil && out != ""
	case "windows":
		ps := `Add-Type -AssemblyName Microsoft.VisualBasic;[Microsoft.VisualBasic.Interaction]::InputBox('` + psQuote(prompt) + `','` + psQuote(title) + `','')`
		out, err := run("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
		return out, err == nil && out != ""
	default:
		for _, c := range [][]string{{"zenity", "--entry", "--title=" + title, "--text=" + prompt}, {"kdialog", "--title", title, "--inputbox", prompt}} {
			if p, err := exec.LookPath(c[0]); err == nil {
				out, err := run(p, c[1:]...)
				return out, err == nil && out != ""
			}
		}
	}
	return "", false
}

// Info shows a message with one OK button (best effort; false if there is no dialog tool).
func Info(title, text string) bool {
	if noDialogs() {
		return false
	}
	switch runtime.GOOS {
	case "darwin":
		_, err := run("osascript", "-e", `display dialog `+appleQuote(text)+` with title `+appleQuote(title)+` buttons {"OK"} default button "OK"`)
		return err == nil
	case "windows":
		ps := `Add-Type -AssemblyName System.Windows.Forms;[void][System.Windows.Forms.MessageBox]::Show('` + psQuote(text) + `','` + psQuote(title) + `')`
		_, err := run("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
		return err == nil
	default:
		for _, c := range [][]string{{"zenity", "--info", "--no-markup", "--title=" + title, "--text=" + text}, {"kdialog", "--title", title, "--msgbox", text}} {
			if p, err := exec.LookPath(c[0]); err == nil {
				_, err := run(p, c[1:]...)
				return err == nil
			}
		}
	}
	return false
}

// Toast shows a passing notification (no button, no window to close). Best effort.
func Toast(text string) {
	if noDialogs() {
		return
	}
	switch runtime.GOOS {
	case "darwin":
		_, _ = run("osascript", "-e", `display notification `+appleQuote(text)+` with title "Jarvis Support"`)
	case "linux":
		if p, err := exec.LookPath("notify-send"); err == nil {
			_, _ = run(p, "Jarvis Support", text)
		}
	}
}

func psQuote(s string) string { return strings.ReplaceAll(s, "'", "''") }
