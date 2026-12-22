// Package perms is the first-run checklist: which access this app needs from the operating system
// and whether it has it. The app never hides, clicks through or grants these itself; it lists them
// plainly so the person at the machine can grant each one in the OS's own settings.
package perms

import (
	"fmt"
	"strings"

	"github.com/jarvis-support/host/internal/camera"
)

// Status of one permission.
const (
	Granted   = "granted"
	Missing   = "missing"
	OnUse     = "asked on first use" // the OS asks the first time it is needed
	Unknown   = "cannot tell"
	NotNeeded = "not needed"
)

// Item is one access the app wants.
type Item struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Why    string `json:"why"`
	Status string `json:"status"`
	Fix    string `json:"fix,omitempty"` // how to grant it
}

// Check lists what this computer's OS needs and the current state of each.
func Check() []Item {
	items := platform()
	ff := Item{ID: "ffmpeg", Name: "ffmpeg (video tool)", Why: "live screen view and camera relay", Status: Granted}
	if _, err := camera.FFmpeg(); err != nil {
		ff.Status, ff.Fix = Missing, "put ffmpeg next to this app or install it (it is only needed for video features)"
	}
	return append(items, ff)
}

// Summary is the compact map sent to Jarvis in the identity report, id -> status.
func Summary(items []Item) map[string]string {
	m := make(map[string]string, len(items))
	for _, it := range items {
		m[it.ID] = it.Status
	}
	return m
}

// Needed returns the items that still need the person's action.
func Needed(items []Item) []Item {
	var out []Item
	for _, it := range items {
		if it.Status == Missing {
			out = append(out, it)
		}
	}
	return out
}

// Render writes the checklist as plain text.
func Render(items []Item) string {
	var b strings.Builder
	b.WriteString("Access Jarvis Support Host asks for on this computer\n")
	b.WriteString("(nothing is granted for you: allow each one yourself in your system settings)\n\n")
	for _, it := range items {
		mark := "[ ]"
		switch it.Status {
		case Granted:
			mark = "[x]"
		case NotNeeded:
			mark = "[-]"
		}
		fmt.Fprintf(&b, "%s %s: %s\n    needed for: %s\n", mark, it.Name, it.Status, it.Why)
		if it.Fix != "" && it.Status != Granted {
			fmt.Fprintf(&b, "    how: %s\n", it.Fix)
		}
	}
	return b.String()
}
