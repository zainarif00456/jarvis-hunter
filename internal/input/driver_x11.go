//go:build linux

package input

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// x11 injects input through the XTEST extension of the X server (pure Go, no xdotool).
type x11 struct {
	mu      sync.Mutex
	c       *xgb.Conn
	root    xproto.Window
	w, h    int
	min     xproto.Keycode
	max     xproto.Keycode
	per     int
	syms    []xproto.Keysym
	shiftKC xproto.Keycode
}

func precheck() error {
	if os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return errors.New("this is a Wayland session: the compositor blocks synthetic input. Log in with an X11 session, or give this app access to /dev/uinput")
	}
	if os.Getenv("DISPLAY") == "" {
		return errors.New("no graphical session (no DISPLAY): there is nothing to control")
	}
	return nil
}

func newDriver() (Driver, error) {
	c, err := xgb.NewConn()
	if err != nil {
		return nil, errors.New("cannot reach the X display: " + err.Error())
	}
	if err := xtest.Init(c); err != nil {
		c.Close()
		return nil, errors.New("this X server has no XTEST extension, so input cannot be sent")
	}
	setup := xproto.Setup(c)
	scr := setup.DefaultScreen(c)
	d := &x11{c: c, root: scr.Root, w: int(scr.WidthInPixels), h: int(scr.HeightInPixels), min: setup.MinKeycode, max: setup.MaxKeycode}
	n := int(d.max) - int(d.min) + 1
	km, err := xproto.GetKeyboardMapping(c, d.min, byte(n)).Reply()
	if err != nil {
		c.Close()
		return nil, err
	}
	d.per, d.syms = int(km.KeysymsPerKeycode), km.Keysyms
	d.shiftKC, _ = d.find(0xffe1)
	return d, nil
}

func (d *x11) Close() { d.c.Close() }

func (d *x11) Size() (int, int, error) { return d.w, d.h, nil }

func (d *x11) SecretFocused() bool { return false } // X11 cannot say; see the README

func (d *x11) fake(typ, detail byte, x, y int16) {
	xtest.FakeInput(d.c, typ, detail, 0, d.root, x, y, 0)
}

func (d *x11) sync() error {
	_, err := xproto.GetInputFocus(d.c).Reply() // round trip: everything before it has been processed
	return err
}

func (d *x11) MoveTo(x, y int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	x, y = max(0, min(x, d.w-1)), max(0, min(y, d.h-1))
	d.fake(xproto.MotionNotify, 0, int16(x), int16(y))
	return d.sync()
}

func (d *x11) Button(b string, down bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := map[string]byte{"left": 1, "middle": 2, "right": 3}[b]
	if n == 0 {
		return errors.New("unknown button " + b)
	}
	t := byte(xproto.ButtonRelease)
	if down {
		t = xproto.ButtonPress
	}
	d.fake(t, n, 0, 0)
	return d.sync()
}

func (d *x11) Scroll(dx, dy int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	click := func(btn byte, n int) {
		for i := 0; i < n; i++ {
			d.fake(xproto.ButtonPress, btn, 0, 0)
			d.fake(xproto.ButtonRelease, btn, 0, 0)
		}
	}
	switch {
	case dy > 0:
		click(5, dy)
	case dy < 0:
		click(4, -dy)
	}
	switch {
	case dx > 0:
		click(7, dx)
	case dx < 0:
		click(6, -dx)
	}
	return d.sync()
}

var named = map[string]xproto.Keysym{
	"enter": 0xff0d, "return": 0xff0d, "tab": 0xff09, "escape": 0xff1b, "esc": 0xff1b, "backspace": 0xff08, "delete": 0xffff,
	"space": 0x20, "up": 0xff52, "down": 0xff54, "left": 0xff51, "right": 0xff53, "home": 0xff50, "end": 0xff57,
	"pageup": 0xff55, "pagedown": 0xff56, "shift": 0xffe1, "ctrl": 0xffe3, "control": 0xffe3, "alt": 0xffe9, "option": 0xffe9,
	"super": 0xffeb, "cmd": 0xffeb, "command": 0xffeb, "win": 0xffeb, "capslock": 0xffe5,
}

func keysymFor(name string) (xproto.Keysym, error) {
	l := strings.ToLower(name)
	if s, ok := named[l]; ok {
		return s, nil
	}
	if len(l) >= 2 && l[0] == 'f' {
		n := 0
		for _, r := range l[1:] {
			if r < '0' || r > '9' {
				n = -1
				break
			}
			n = n*10 + int(r-'0')
		}
		if n >= 1 && n <= 24 {
			return xproto.Keysym(0xffbe + n - 1), nil
		}
	}
	if utf8.RuneCountInString(name) == 1 {
		return runeKeysym(firstRune(name)), nil
	}
	return 0, errors.New("unknown key " + name)
}

func firstRune(s string) rune { r, _ := utf8.DecodeRuneInString(s); return r }

func runeKeysym(r rune) xproto.Keysym {
	switch {
	case r == '\n':
		return 0xff0d
	case r == '\t':
		return 0xff09
	case r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xff:
		return xproto.Keysym(r)
	}
	return xproto.Keysym(0x01000000 | uint32(r))
}

// find returns the keycode that produces sym and whether Shift is needed.
func (d *x11) find(sym xproto.Keysym) (xproto.Keycode, bool) {
	for kc := 0; kc < int(d.max)-int(d.min)+1; kc++ {
		for lvl := 0; lvl < min(2, d.per); lvl++ {
			if d.syms[kc*d.per+lvl] == sym {
				return d.min + xproto.Keycode(kc), lvl == 1
			}
		}
	}
	return 0, false
}

func (d *x11) press(kc xproto.Keycode, down bool) {
	t := byte(xproto.KeyRelease)
	if down {
		t = xproto.KeyPress
	}
	d.fake(t, byte(kc), 0, 0)
}

func (d *x11) Key(name string, down bool) error {
	sym, err := keysymFor(name)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	kc, shift := d.find(sym)
	if kc == 0 {
		return d.typeRemapped(sym)
	}
	if shift && down && d.shiftKC != 0 {
		d.press(d.shiftKC, true)
	}
	d.press(kc, down)
	if shift && !down && d.shiftKC != 0 {
		d.press(d.shiftKC, false)
	}
	return d.sync()
}

// typeRemapped types a character the keyboard layout has no key for, by lending a spare keycode.
func (d *x11) typeRemapped(sym xproto.Keysym) error {
	spare := d.max
	for kc := int(d.max); kc >= int(d.min); kc-- {
		empty := true
		for l := 0; l < d.per; l++ {
			if d.syms[(kc-int(d.min))*d.per+l] != 0 {
				empty = false
			}
		}
		if empty {
			spare = xproto.Keycode(kc)
			break
		}
	}
	orig := append([]xproto.Keysym(nil), d.syms[(int(spare)-int(d.min))*d.per:(int(spare)-int(d.min)+1)*d.per]...)
	lend := make([]xproto.Keysym, d.per)
	for i := range lend {
		lend[i] = sym
	}
	if err := xproto.ChangeKeyboardMappingChecked(d.c, 1, spare, byte(d.per), lend).Check(); err != nil {
		return err
	}
	time.Sleep(25 * time.Millisecond) // let clients notice the new mapping
	d.press(spare, true)
	d.press(spare, false)
	err := d.sync()
	time.Sleep(15 * time.Millisecond)
	_ = xproto.ChangeKeyboardMappingChecked(d.c, 1, spare, byte(d.per), orig).Check()
	return err
}

func (d *x11) Text(s string) error {
	for _, r := range s {
		sym := runeKeysym(r)
		d.mu.Lock()
		kc, shift := d.find(sym)
		var err error
		if kc == 0 {
			err = d.typeRemapped(sym)
		} else {
			if shift && d.shiftKC != 0 {
				d.press(d.shiftKC, true)
			}
			d.press(kc, true)
			d.press(kc, false)
			if shift && d.shiftKC != 0 {
				d.press(d.shiftKC, false)
			}
			err = d.sync()
		}
		d.mu.Unlock()
		if err != nil {
			return err
		}
		time.Sleep(4 * time.Millisecond)
	}
	return nil
}
