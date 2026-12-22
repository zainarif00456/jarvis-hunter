package input

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	mu     sync.Mutex
	log    []string
	secret bool
	closed bool
}

func (f *fake) rec(s string) error      { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock(); return nil }
func (f *fake) Size() (int, int, error) { return 1000, 500, nil }
func (f *fake) MoveTo(x, y int) error   { return f.rec("move " + itoa(x) + "," + itoa(y)) }
func (f *fake) Button(b string, d bool) error {
	return f.rec("button " + b + map[bool]string{true: " down", false: " up"}[d])
}
func (f *fake) Scroll(dx, dy int) error { return f.rec("scroll " + itoa(dx) + "," + itoa(dy)) }
func (f *fake) Key(n string, d bool) error {
	return f.rec("key " + n + map[bool]string{true: " down", false: " up"}[d])
}
func (f *fake) Text(s string) error { return f.rec("text " + s) }
func (f *fake) SecretFocused() bool { return f.secret }
func (f *fake) Close()              { f.closed = true }

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func ctl(t *testing.T) (*Controller, *fake) {
	t.Helper()
	f := &fake{}
	c := New(t.TempDir())
	c.newDrv = func() (Driver, error) { return f, nil }
	return c, f
}

func do(c *Controller, v any) error {
	raw, _ := json.Marshal(v)
	_, err := c.Do(context.Background(), nil, "x", raw)
	return err
}

func start(t *testing.T, c *Controller, ttl float64) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"ttl_s": ttl})
	if _, err := c.Start(context.Background(), nil, "", raw); err != nil && !strings.Contains(err.Error(), "Wayland") && !strings.Contains(err.Error(), "DISPLAY") {
		t.Fatal(err)
	} else if err != nil {
		t.Skip("no X display here: " + err.Error())
	}
}

func TestOffByDefaultAndWhyItIsOff(t *testing.T) {
	c, _ := ctl(t)
	err := do(c, map[string]any{"do": "click", "x": 0.5, "y": 0.5})
	if err == nil || !strings.Contains(err.Error(), "control.start") {
		t.Fatalf("input must be refused until control.start: %v", err)
	}
}

func TestActionsMapToTheScreenAndNeedAGrant(t *testing.T) {
	c, f := ctl(t)
	start(t, c, 60)
	if err := do(c, map[string]any{"actions": []map[string]any{
		{"do": "click", "x": 0.5, "y": 0.5, "button": "right"},
		{"do": "scroll", "dy": 3},
		{"do": "hotkey", "keys": "ctrl+shift+t"},
		{"do": "type", "text": "hello"},
	}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"move 499,249", "button right down", "button right up", "scroll 0,3",
		"key ctrl down", "key shift down", "key t down", "key t up", "key shift up", "key ctrl up", "text hello"}
	if strings.Join(f.log, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %v\nwant %v", f.log, want)
	}
	if err := do(c, map[string]any{"do": "click", "x": 1.5, "y": 0.1}); err == nil {
		t.Fatal("out-of-range fractions must be refused")
	}
}

func TestKillSwitchBlocksEvenAnActiveGrant(t *testing.T) {
	c, f := ctl(t)
	start(t, c, 60)
	if err := do(c, map[string]any{"do": "move", "x": 0.1, "y": 0.1}); err != nil {
		t.Fatal(err)
	}
	if err := SetKill(c.dir, true); err != nil {
		t.Fatal(err)
	}
	n := len(f.log)
	err := do(c, map[string]any{"do": "click", "x": 0.2, "y": 0.2})
	if err == nil || !strings.Contains(err.Error(), "kill switch") || len(f.log) != n {
		t.Fatalf("kill switch must stop input at once: %v %v", err, f.log)
	}
	if _, err := c.Start(context.Background(), nil, "", nil); err == nil {
		t.Fatal("start must refuse while the kill switch is on")
	}
	SetKill(c.dir, false)
	if err := do(c, map[string]any{"do": "move", "x": 0.3, "y": 0.3}); err != nil {
		t.Fatalf("after switching it off again the grant still holds: %v", err)
	}
}

func TestGrantEndsByItselfAndOnRevoke(t *testing.T) {
	c, f := ctl(t)
	var events []string
	var mu sync.Mutex
	c.OnChange = func(on bool, why string) {
		mu.Lock()
		events = append(events, map[bool]string{true: "on", false: "off:" + why}[on])
		mu.Unlock()
	}
	start(t, c, 0.2)
	time.Sleep(450 * time.Millisecond)
	if err := do(c, map[string]any{"do": "move", "x": 0.1, "y": 0.1}); err == nil {
		t.Fatal("an idle grant must expire")
	}
	if !f.closed {
		t.Fatal("the driver must be released when control ends")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0] != "on" || events[1] != "off:idle timeout" {
		t.Fatalf("the change must be reported: %v", events)
	}
}

func TestPasswordFieldsAreNotTypedInto(t *testing.T) {
	c, f := ctl(t)
	start(t, c, 60)
	f.secret = true
	for _, a := range []map[string]any{{"do": "type", "text": "hunter2"}, {"do": "key", "key": "a"}, {"do": "hotkey", "keys": "ctrl+v"}} {
		if err := do(c, a); err == nil || !strings.Contains(err.Error(), "password") {
			t.Fatalf("%v must be refused while a password field has focus: %v", a, err)
		}
	}
	if err := do(c, map[string]any{"do": "click", "x": 0.5, "y": 0.5}); err != nil {
		t.Fatalf("clicking is still fine: %v", err)
	}
}
