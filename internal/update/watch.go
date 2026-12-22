package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Pending records an update that has been installed but not yet proven (it has not connected). If the
// new version never proves itself, the old one is restored: after three starts without success, or
// five minutes running without success.
type Pending struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	Applied  time.Time `json:"applied"`
	Starts   int       `json:"starts"`
	Rollback bool      `json:"-"`
}

const (
	maxStarts   = 3
	proveWithin = 5 * time.Minute
)

func pendingPath(dir string) string { return filepath.Join(dir, "update-pending.json") }

// MarkPending is called right after Apply.
func MarkPending(dir, from, to string) error {
	raw, _ := json.Marshal(Pending{From: from, To: to, Applied: time.Now()})
	return os.WriteFile(pendingPath(dir), raw, 0o600)
}

// OnStart is called at every start of the app. It counts the start and says whether the previous
// update must be rolled back now (the new version keeps failing).
func OnStart(dir string) (p *Pending, rollbackNow bool) {
	raw, err := os.ReadFile(pendingPath(dir))
	if err != nil {
		return nil, false
	}
	var pend Pending
	if json.Unmarshal(raw, &pend) != nil {
		_ = os.Remove(pendingPath(dir))
		return nil, false
	}
	pend.Starts++
	if pend.Starts > maxStarts {
		_ = os.Remove(pendingPath(dir))
		return &pend, true
	}
	raw, _ = json.Marshal(pend)
	_ = os.WriteFile(pendingPath(dir), raw, 0o600)
	return &pend, false
}

// Proven is called when the new version has connected: the update is good.
func Proven(dir string) { _ = os.Remove(pendingPath(dir)) }

// Overdue reports whether a pending update has run too long without proving itself.
func Overdue(p *Pending) bool { return p != nil && time.Since(p.Applied) > proveWithin }

// StillPending reports whether the marker is still there.
func StillPending(dir string) bool { _, err := os.Stat(pendingPath(dir)); return err == nil }
