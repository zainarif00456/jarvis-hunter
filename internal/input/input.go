// Package input drives this computer's mouse and keyboard on Jarvis's behalf: the "hands" that go
// with the live screen. It is OFF until somebody explicitly turns it on (control.start), it turns
// itself off again (idle timeout, lost connection, the local kill switch), and every action is
// written to the action log. It is for operating the user interface, not for supplying credentials:
// the person at the computer types passwords themselves, and where the OS can say a password field
// has focus the app refuses to type there.
package input

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jarvis-support/host/internal/ops"
)

// Driver is the per-OS part.
type Driver interface {
	Size() (w, h int, err error)
	MoveTo(x, y int) error
	Button(button string, down bool) error // left | right | middle
	Scroll(dx, dy int) error               // positive dy = scroll down, dx = right (in "clicks")
	Key(name string, down bool) error      // a key name from KeyNames, or a single character
	Text(s string) error                   // type text as characters
	SecretFocused() bool                   // true when the OS says a password field has focus
	Close()
}

// KillFile is the local kill switch: while a file with this name exists in the config folder, no
// input is injected. `jarvis-host input off` creates it, `input on` removes it.
const KillFile = "input.off"

// DefaultTTL is how long a control grant lasts without activity.
const DefaultTTL = 10 * time.Minute

// Controller holds the grant and the driver.
type Controller struct {
	dir    string
	newDrv func() (Driver, error)
	now    func() time.Time

	mu      sync.Mutex
	drv     Driver
	granted bool
	ttl     time.Duration
	last    time.Time
	reason  string
	timer   *time.Timer
	// OnChange is told when control turns on or off (for the action log / a notice).
	OnChange func(on bool, why string)
}

// New makes a Controller. dir is the config folder (for the kill file).
func New(dir string) *Controller { return &Controller{dir: dir, newDrv: newDriver, now: time.Now} }

// Status reports the grant.
func (c *Controller) Status() ops.Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := ops.Result{"active": c.activeLocked(), "kill_switch": c.killed()}
	if c.granted {
		r["idle_ttl_s"] = int(c.ttl.Seconds())
		r["expires_in_s"] = max(0, int((c.ttl - c.now().Sub(c.last)).Seconds()))
	}
	if c.reason != "" {
		r["last_stop_reason"] = c.reason
	}
	return r
}

func (c *Controller) killed() bool {
	_, err := os.Stat(filepath.Join(c.dir, KillFile))
	return err == nil
}

func (c *Controller) activeLocked() bool {
	return c.granted && !c.killed() && c.now().Sub(c.last) <= c.ttl
}

// Start turns control on. ttl is the idle time after which it turns itself off.
func (c *Controller) Start(_ context.Context, _ ops.Sender, _ string, raw json.RawMessage) (ops.Result, error) {
	var a struct {
		TTLS float64 `json:"ttl_s"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &a)
	}
	if c.killed() {
		return nil, errors.New("the kill switch is on at this computer (`jarvis-host input on` turns it off): input control is blocked")
	}
	if err := precheck(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drv == nil {
		d, err := c.newDrv()
		if err != nil {
			return nil, err
		}
		c.drv = d
	}
	c.ttl = DefaultTTL
	if a.TTLS > 0 {
		c.ttl = min(time.Duration(a.TTLS*float64(time.Second)), 8*time.Hour)
	}
	was := c.granted
	c.granted, c.last, c.reason = true, c.now(), ""
	c.armLocked()
	w, h, _ := c.drv.Size()
	if !was && c.OnChange != nil {
		go c.OnChange(true, "")
	}
	return ops.Result{"active": true, "idle_ttl_s": int(c.ttl.Seconds()), "screen_width": w, "screen_height": h}, nil
}

// armLocked (re)starts the idle timer.
func (c *Controller) armLocked() {
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(c.ttl+50*time.Millisecond, func() { c.Revoke("idle timeout") })
}

// Revoke turns control off.
func (c *Controller) Revoke(why string) {
	c.mu.Lock()
	was := c.granted
	c.granted, c.reason = false, why
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.drv != nil {
		c.drv.Close()
		c.drv = nil
	}
	cb := c.OnChange
	c.mu.Unlock()
	if was && cb != nil {
		cb(false, why)
	}
}

// Stop is the control.stop operation.
func (c *Controller) Stop(context.Context, ops.Sender, string, json.RawMessage) (ops.Result, error) {
	c.Revoke("stopped by Jarvis")
	return ops.Result{"active": false}, nil
}

// StatusOp is the control.status operation.
func (c *Controller) StatusOp(context.Context, ops.Sender, string, json.RawMessage) (ops.Result, error) {
	return c.Status(), nil
}

// Action is one thing to do.
type Action struct {
	Do      string  `json:"do"` // move | click | double_click | down | up | drag | scroll | key | hotkey | type
	X       float64 `json:"x"`  // 0..1 across the screen (or pixels when pixels is true)
	Y       float64 `json:"y"`
	ToX     float64 `json:"to_x"`
	ToY     float64 `json:"to_y"`
	Pixels  bool    `json:"pixels"`
	Button  string  `json:"button"`
	DX      int     `json:"dx"`
	DY      int     `json:"dy"`
	Key     string  `json:"key"`
	Keys    string  `json:"keys"` // hotkey: "ctrl+shift+t"
	Text    string  `json:"text"`
	DelayMS int     `json:"delay_ms"`
}

// Do is the input.do operation: one action or a list, run in order.
func (c *Controller) Do(ctx context.Context, _ ops.Sender, _ string, raw json.RawMessage) (ops.Result, error) {
	var in struct {
		Action
		Actions []Action `json:"actions"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("bad arguments: %w", err)
	}
	list := in.Actions
	if len(list) == 0 {
		list = []Action{in.Action}
	}
	if len(list) > 200 {
		return nil, errors.New("at most 200 actions per call")
	}
	done := 0
	for _, a := range list {
		if ctx.Err() != nil {
			return ops.Result{"done": done}, errors.New("cancelled")
		}
		drv, err := c.driver()
		if err != nil {
			return ops.Result{"done": done}, err
		}
		if err := c.run(drv, a); err != nil {
			return ops.Result{"done": done}, fmt.Errorf("action %d (%s): %w", done+1, a.Do, err)
		}
		done++
		if a.DelayMS > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(min(a.DelayMS, 5000)) * time.Millisecond):
			}
		}
	}
	return ops.Result{"done": done}, nil
}

// driver returns the driver if control is on, refreshing the idle timer; otherwise says why not.
func (c *Controller) driver() (Driver, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.killed():
		return nil, errors.New("blocked: the kill switch is on at this computer")
	case !c.granted:
		why := "input control is off: call control.start first"
		if c.reason != "" {
			why += " (it ended: " + c.reason + ")"
		}
		return nil, errors.New(why)
	case c.now().Sub(c.last) > c.ttl:
		return nil, errors.New("input control timed out from inactivity: call control.start again")
	}
	c.last = c.now()
	c.armLocked()
	return c.drv, nil
}

func (c *Controller) point(d Driver, x, y float64, pixels bool) (int, int, error) {
	w, h, err := d.Size()
	if err != nil {
		return 0, 0, err
	}
	if pixels {
		return int(x), int(y), nil
	}
	if x < 0 || x > 1 || y < 0 || y > 1 {
		return 0, 0, errors.New("x and y are fractions of the screen between 0 and 1 (or set pixels)")
	}
	return int(x * float64(w-1)), int(y * float64(h-1)), nil
}

func button(b string) (string, error) {
	switch strings.ToLower(b) {
	case "", "left":
		return "left", nil
	case "right", "middle":
		return strings.ToLower(b), nil
	}
	return "", errors.New("button must be left, right or middle")
}

func (c *Controller) run(d Driver, a Action) error {
	typing := a.Do == "type" || a.Do == "key" || a.Do == "hotkey"
	if typing && d.SecretFocused() {
		return errors.New("a password field has focus: the person at this computer must type there themselves")
	}
	switch a.Do {
	case "move":
		x, y, err := c.point(d, a.X, a.Y, a.Pixels)
		if err != nil {
			return err
		}
		return d.MoveTo(x, y)
	case "click", "double_click", "down", "up":
		b, err := button(a.Button)
		if err != nil {
			return err
		}
		if a.X != 0 || a.Y != 0 || a.Pixels {
			x, y, err := c.point(d, a.X, a.Y, a.Pixels)
			if err != nil {
				return err
			}
			if err := d.MoveTo(x, y); err != nil {
				return err
			}
		}
		switch a.Do {
		case "down":
			return d.Button(b, true)
		case "up":
			return d.Button(b, false)
		}
		n := 1
		if a.Do == "double_click" {
			n = 2
		}
		for i := 0; i < n; i++ {
			if err := d.Button(b, true); err != nil {
				return err
			}
			if err := d.Button(b, false); err != nil {
				return err
			}
			time.Sleep(40 * time.Millisecond)
		}
		return nil
	case "drag":
		b, err := button(a.Button)
		if err != nil {
			return err
		}
		x, y, err := c.point(d, a.X, a.Y, a.Pixels)
		if err != nil {
			return err
		}
		tx, ty, err := c.point(d, a.ToX, a.ToY, a.Pixels)
		if err != nil {
			return err
		}
		if err := d.MoveTo(x, y); err != nil {
			return err
		}
		if err := d.Button(b, true); err != nil {
			return err
		}
		const steps = 12
		for i := 1; i <= steps; i++ {
			if err := d.MoveTo(x+(tx-x)*i/steps, y+(ty-y)*i/steps); err != nil {
				_ = d.Button(b, false)
				return err
			}
			time.Sleep(12 * time.Millisecond)
		}
		return d.Button(b, false)
	case "scroll":
		return d.Scroll(a.DX, a.DY)
	case "key":
		if a.Key == "" {
			return errors.New("no key given")
		}
		if err := d.Key(a.Key, true); err != nil {
			return err
		}
		return d.Key(a.Key, false)
	case "hotkey":
		keys := strings.Split(a.Keys, "+")
		if a.Keys == "" || len(keys) == 0 {
			return errors.New("no keys given (e.g. ctrl+shift+t)")
		}
		for i, k := range keys {
			if err := d.Key(strings.TrimSpace(k), true); err != nil {
				for _, p := range keys[:i] {
					_ = d.Key(strings.TrimSpace(p), false)
				}
				return err
			}
		}
		for i := len(keys) - 1; i >= 0; i-- {
			_ = d.Key(strings.TrimSpace(keys[i]), false)
		}
		return nil
	case "type":
		if a.Text == "" {
			return errors.New("no text given")
		}
		return d.Text(a.Text)
	}
	return fmt.Errorf("unknown action %q", a.Do)
}

// KeyNames are the key names every driver understands (plus single characters and f1..f12).
var KeyNames = []string{"enter", "return", "tab", "escape", "esc", "backspace", "delete", "space", "up", "down", "left", "right",
	"home", "end", "pageup", "pagedown", "shift", "ctrl", "control", "alt", "option", "super", "cmd", "command", "win", "capslock"}

// SetKill turns the local kill switch on or off (used by `jarvis-host input off|on`).
func SetKill(dir string, on bool) error {
	p := filepath.Join(dir, KillFile)
	if on {
		return os.WriteFile(p, []byte("input control blocked by the person at this computer\n"), 0o600)
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
