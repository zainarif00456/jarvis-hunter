//go:build windows

package input

import (
	"errors"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// Windows injects with SendInput (user32). Limits: Windows blocks synthetic input into elevated
// windows, UAC prompts and the lock screen unless the app itself runs elevated (UIPI). Primary
// monitor only for now.
var (
	user32      = syscall.NewLazyDLL("user32.dll")
	pSendInput  = user32.NewProc("SendInput")
	pGetMetrics = user32.NewProc("GetSystemMetrics")
	pVkKeyScan  = user32.NewProc("VkKeyScanW")
)

const (
	inMouse    = 0
	inKeyboard = 1
	mvMove     = 0x0001
	mvAbs      = 0x8000
	mvWheel    = 0x0800
	mvHWheel   = 0x1000
	kfKeyUp    = 0x0002
	kfUnicode  = 0x0004
)

type mouseInput struct {
	dx, dy      int32
	mouseData   uint32
	flags, time uint32
	extra       uintptr
}
type keybdInput struct {
	vk, scan    uint16
	flags, time uint32
	extra       uintptr
}
type mouseEvt struct {
	typ uint32
	_   uint32
	mi  mouseInput
}
type keyEvt struct {
	typ uint32
	_   uint32
	ki  keybdInput
	_   [8]byte
}

type win struct{}

func precheck() error              { return nil }
func newDriver() (Driver, error)   { return &win{}, nil }
func (w *win) Close()              {}
func (w *win) SecretFocused() bool { return false }

func (w *win) Size() (int, int, error) {
	cx, _, _ := pGetMetrics.Call(0)
	cy, _, _ := pGetMetrics.Call(1)
	if cx == 0 || cy == 0 {
		return 0, 0, errors.New("could not read the screen size")
	}
	return int(cx), int(cy), nil
}

func sendMouse(flags uint32, dx, dy int32, data uint32) error {
	e := mouseEvt{typ: inMouse, mi: mouseInput{dx: dx, dy: dy, mouseData: data, flags: flags}}
	r, _, err := pSendInput.Call(1, uintptr(unsafe.Pointer(&e)), unsafe.Sizeof(e))
	if r != 1 {
		return errors.New("Windows refused the input (blocked by an elevated window or the lock screen?): " + err.Error())
	}
	return nil
}

func sendKey(vk, scan uint16, flags uint32) error {
	e := keyEvt{typ: inKeyboard, ki: keybdInput{vk: vk, scan: scan, flags: flags}}
	r, _, err := pSendInput.Call(1, uintptr(unsafe.Pointer(&e)), unsafe.Sizeof(e))
	if r != 1 {
		return errors.New("Windows refused the input (blocked by an elevated window or the lock screen?): " + err.Error())
	}
	return nil
}

func (w *win) MoveTo(x, y int) error {
	cw, ch, err := w.Size()
	if err != nil {
		return err
	}
	return sendMouse(mvMove|mvAbs, int32(x*65535/max(cw-1, 1)), int32(y*65535/max(ch-1, 1)), 0)
}

func (w *win) Button(b string, down bool) error {
	flags := map[string][2]uint32{"left": {0x2, 0x4}, "right": {0x8, 0x10}, "middle": {0x20, 0x40}}[b]
	if flags[0] == 0 {
		return errors.New("unknown button " + b)
	}
	if down {
		return sendMouse(flags[0], 0, 0, 0)
	}
	return sendMouse(flags[1], 0, 0, 0)
}

func (w *win) Scroll(dx, dy int) error {
	if dy != 0 {
		if err := sendMouse(mvWheel, 0, 0, uint32(int32(-dy*120))); err != nil { // positive dy = down = negative wheel
			return err
		}
	}
	if dx != 0 {
		return sendMouse(mvHWheel, 0, 0, uint32(int32(dx*120)))
	}
	return nil
}

var vks = map[string]uint16{"enter": 0x0D, "return": 0x0D, "tab": 0x09, "escape": 0x1B, "esc": 0x1B, "backspace": 0x08, "delete": 0x2E,
	"space": 0x20, "left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28, "home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
	"shift": 0x10, "ctrl": 0x11, "control": 0x11, "alt": 0x12, "option": 0x12, "super": 0x5B, "cmd": 0x5B, "command": 0x5B, "win": 0x5B, "capslock": 0x14}

func (w *win) Key(name string, down bool) error {
	l := strings.ToLower(name)
	vk, ok := vks[l]
	if !ok && len(l) >= 2 && l[0] == 'f' {
		n := 0
		for _, r := range l[1:] {
			if r < '0' || r > '9' {
				n = -1
				break
			}
			n = n*10 + int(r-'0')
		}
		if n >= 1 && n <= 24 {
			vk, ok = uint16(0x70+n-1), true
		}
	}
	shift := false
	if !ok {
		r := []rune(name)
		if len(r) != 1 {
			return errors.New("unknown key " + name)
		}
		res, _, _ := pVkKeyScan.Call(uintptr(r[0]))
		if res == 0xFFFF {
			return w.Text(name)
		}
		vk, shift = uint16(res&0xff), res&0x100 != 0
	}
	var fl uint32
	if !down {
		fl = kfKeyUp
	}
	if shift && down {
		_ = sendKey(0x10, 0, 0)
	}
	err := sendKey(vk, 0, fl)
	if shift && !down {
		_ = sendKey(0x10, 0, kfKeyUp)
	}
	return err
}

func (w *win) Text(s string) error {
	for _, u := range utf16.Encode([]rune(s)) {
		if err := sendKey(0, u, kfUnicode); err != nil {
			return err
		}
		if err := sendKey(0, u, kfUnicode|kfKeyUp); err != nil {
			return err
		}
	}
	return nil
}
