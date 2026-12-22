//go:build darwin

package input

import (
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"
)

// macOS injects Quartz events (CoreGraphics through purego, no cgo). It needs the Accessibility
// permission for THIS app. macOS ties that permission to the app's code signature: with the current
// ad-hoc (unsigned) build, every new build looks like a different app and the permission must be
// granted again after an update. Developer ID signing fixes that. NOT yet run on a real Mac.

const (
	cgLib = "/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics"
	asLib = "/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices"
	hiLib = "/System/Library/Frameworks/Carbon.framework/Carbon"
)

type cgPoint struct{ X, Y float64 }
type cgRect struct{ X, Y, W, H float64 }

type mac struct {
	mu          sync.Mutex
	post        func(tap uint32, ev uintptr)
	release     func(ev uintptr)
	mouseEvent  func(src uintptr, typ uint32, p cgPoint, btn uint32) uintptr
	keyEvent    func(src uintptr, code uint16, down bool) uintptr
	setUnicode  func(ev uintptr, n uint64, s *uint16)
	setFlags    func(ev uintptr, flags uint64)
	scrollEvent func(src uintptr, units uint32, count uint32, w1, w2 int32) uintptr
	mainDisplay func() uint32
	bounds      func(id uint32) cgRect
	secure      func() bool
	pos         cgPoint
	held        map[string]bool
	flags       uint64
}

func precheck() error {
	ok, known := trusted()
	if known && !ok {
		return errors.New("macOS has not allowed Accessibility for Jarvis Support Host, so it cannot move the mouse or type. " +
			"Open System Settings > Privacy & Security > Accessibility and turn it on, then run control.start again. " +
			"(With the unsigned build this must be repeated after every app update.)")
	}
	return nil
}

func trusted() (granted, known bool) {
	defer func() {
		if recover() != nil {
			granted, known = false, false
		}
	}()
	h, err := purego.Dlopen(asLib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return false, false
	}
	var f func() bool
	purego.RegisterLibFunc(&f, h, "AXIsProcessTrusted")
	return f(), true
}

func newDriver() (d Driver, err error) {
	defer func() {
		if r := recover(); r != nil {
			d, err = nil, errors.New("could not load the macOS input APIs")
		}
	}()
	cg, e := purego.Dlopen(cgLib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if e != nil {
		return nil, e
	}
	m := &mac{held: map[string]bool{}}
	purego.RegisterLibFunc(&m.post, cg, "CGEventPost")
	purego.RegisterLibFunc(&m.release, cg, "CFRelease")
	purego.RegisterLibFunc(&m.mouseEvent, cg, "CGEventCreateMouseEvent")
	purego.RegisterLibFunc(&m.keyEvent, cg, "CGEventCreateKeyboardEvent")
	purego.RegisterLibFunc(&m.setUnicode, cg, "CGEventKeyboardSetUnicodeString")
	purego.RegisterLibFunc(&m.setFlags, cg, "CGEventSetFlags")
	purego.RegisterLibFunc(&m.scrollEvent, cg, "CGEventCreateScrollWheelEvent")
	purego.RegisterLibFunc(&m.mainDisplay, cg, "CGMainDisplayID")
	purego.RegisterLibFunc(&m.bounds, cg, "CGDisplayBounds")
	if ca, e := purego.Dlopen(hiLib, purego.RTLD_NOW|purego.RTLD_GLOBAL); e == nil {
		func() {
			defer func() { _ = recover() }()
			purego.RegisterLibFunc(&m.secure, ca, "IsSecureEventInputEnabled")
		}()
	}
	return m, nil
}

func (m *mac) Close() {}

// SecretFocused: macOS turns on "secure event input" while a password field has focus.
func (m *mac) SecretFocused() bool {
	if m.secure == nil {
		return false
	}
	return m.secure()
}

func (m *mac) Size() (int, int, error) {
	r := m.bounds(m.mainDisplay())
	if r.W <= 0 || r.H <= 0 {
		return 0, 0, errors.New("could not read the screen size")
	}
	return int(r.W), int(r.H), nil
}

const hid = 0 // kCGHIDEventTap

func (m *mac) send(ev uintptr) {
	if ev == 0 {
		return
	}
	m.post(hid, ev)
	m.release(ev)
}

func (m *mac) mouse(typ uint32, p cgPoint, btn uint32) {
	m.send(m.mouseEvent(0, typ, p, btn))
}

func (m *mac) MoveTo(x, y int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pos = cgPoint{float64(x), float64(y)}
	typ, btn := uint32(5), uint32(0) // mouse moved
	switch {
	case m.held["left"]:
		typ, btn = 6, 0 // left dragged
	case m.held["right"]:
		typ, btn = 7, 1
	}
	m.mouse(typ, m.pos, btn)
	return nil
}

func (m *mac) Button(b string, down bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	types := map[string][2]uint32{"left": {1, 2}, "right": {3, 4}, "middle": {25, 26}}
	t, ok := types[b]
	if !ok {
		return errors.New("unknown button " + b)
	}
	btn := map[string]uint32{"left": 0, "right": 1, "middle": 2}[b]
	m.held[b] = down
	if down {
		m.mouse(t[0], m.pos, btn)
	} else {
		m.mouse(t[1], m.pos, btn)
	}
	return nil
}

func (m *mac) Scroll(dx, dy int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.send(m.scrollEvent(0, 1, 2, int32(-dy), int32(-dx))) // lines; positive dy = down = negative wheel
	return nil
}

var mods = map[string]uint64{"shift": 0x20000, "ctrl": 0x40000, "control": 0x40000, "alt": 0x80000, "option": 0x80000,
	"cmd": 0x100000, "command": 0x100000, "super": 0x100000, "win": 0x100000}

var codes = map[string]uint16{"enter": 36, "return": 36, "tab": 48, "space": 49, "backspace": 51, "delete": 117, "escape": 53, "esc": 53,
	"left": 123, "right": 124, "down": 125, "up": 126, "home": 115, "end": 119, "pageup": 116, "pagedown": 121, "capslock": 57,
	"shift": 56, "ctrl": 59, "control": 59, "alt": 58, "option": 58, "cmd": 55, "command": 55, "super": 55, "win": 55,
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13, "e": 14, "r": 15,
	"y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25, "7": 26, "-": 27, "8": 28, "0": 29,
	"]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35, "l": 37, "j": 38, "'": 39, "k": 40, ";": 41, "\\": 42, ",": 43, "/": 44,
	"n": 45, "m": 46, ".": 47, "`": 50,
	"f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97, "f7": 98, "f8": 100, "f9": 101, "f10": 109, "f11": 103, "f12": 111}

func (m *mac) Key(name string, down bool) error {
	l := strings.ToLower(name)
	code, ok := codes[l]
	if !ok {
		return errors.New("unknown key " + name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if f, isMod := mods[l]; isMod {
		if down {
			m.flags |= f
		} else {
			m.flags &^= f
		}
	}
	ev := m.keyEvent(0, code, down)
	if ev != 0 && m.flags != 0 {
		m.setFlags(ev, m.flags)
	}
	m.send(ev)
	return nil
}

func (m *mac) Text(s string) error {
	for _, r := range s {
		u := utf16.Encode([]rune{r})
		for _, down := range []bool{true, false} {
			m.mu.Lock()
			ev := m.keyEvent(0, 0, down)
			if ev != 0 {
				m.setUnicode(ev, uint64(len(u)), (*uint16)(unsafe.Pointer(&u[0])))
			}
			m.send(ev)
			m.mu.Unlock()
		}
		time.Sleep(4 * time.Millisecond)
	}
	return nil
}
