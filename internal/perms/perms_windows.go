//go:build windows

package perms

import "github.com/jarvis-support/host/internal/sweep"

func platform() []Item {
	elev := Item{ID: "elevated", Name: "Administrator rights", Why: "controlling elevated (admin) windows, installing software", Status: Granted}
	if !sweep.IsAdmin() {
		elev.Status = Missing
		elev.Fix = "optional: run the app as administrator, or accept the UAC prompt when Jarvis asks. Windows blocks controlling admin windows from a normal app"
	}
	return []Item{
		{ID: "screen", Name: "Screen capture", Why: "screenshots and live screen view", Status: NotNeeded},
		{ID: "input", Name: "Keyboard and mouse control", Why: "driving this computer by hand from Jarvis", Status: NotNeeded},
		elev,
	}
}
