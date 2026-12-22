//go:build linux

package input

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A real X server (Xvfb on a private display, never the desktop) and xev watching what arrives.
func TestRealX11DriverMovesClicksAndTypes(t *testing.T) {
	for _, tool := range []string{"Xvfb", "xev", "stdbuf"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	num := 90
	for ; num < 99; num++ { // a free display number (no lock file left by anything)
		if _, err := os.Stat(fmt.Sprintf("/tmp/.X%d-lock", num)); err != nil {
			break
		}
	}
	display := fmt.Sprintf(":%d", num)
	xvfb := exec.Command("Xvfb", display, "-screen", "0", "800x600x24", "-nolisten", "tcp")
	if err := xvfb.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { xvfb.Process.Signal(syscall.SIGTERM); xvfb.Wait() }() // TERM lets it remove its lock file
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", fmt.Sprintf("/tmp/.X11-unix/X%d", num)); err == nil {
			c.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Setenv("DISPLAY", display)
	t.Setenv("XDG_SESSION_TYPE", "x11")

	xev := exec.Command("stdbuf", "-oL", "xev", "-display", display, "-root", "-event", "mouse", "-event", "keyboard")
	out, _ := xev.StdoutPipe()
	xev.Stderr = os.Stderr
	if err := xev.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { xev.Process.Kill(); xev.Wait() }()
	var mu sync.Mutex
	var seen strings.Builder
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			mu.Lock()
			seen.WriteString(sc.Text() + "\n")
			mu.Unlock()
		}
	}()
	time.Sleep(1200 * time.Millisecond)

	c := New(t.TempDir())
	start(t, c, 60)
	if err := do(c, map[string]any{"actions": []map[string]any{
		{"do": "click", "x": 0.25, "y": 0.5},
		{"do": "type", "text": "Hi é!"},
		{"do": "hotkey", "keys": "ctrl+a"},
		{"do": "key", "key": "enter"},
		{"do": "scroll", "dy": 2},
	}}); err != nil {
		t.Fatal(err)
	}
	wants := []string{
		"root:(199,299)", // 0.25*799, 0.5*599 on an 800x600 screen
		"ButtonPress event", "button 1",
		"keysym 0x48, H", "keysym 0x69, i", "keysym 0x20, space", "keysym 0xe9, eacute", "keysym 0x21, exclam",
		"keysym 0xffe3, Control_L", "keysym 0x61, a", "keysym 0xff0d, Return",
		"button 5", // scroll down
	}
	var got string
	missing := wants
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		mu.Lock()
		got = seen.String()
		mu.Unlock()
		missing = missing[:0:0]
		for _, w := range wants {
			if !strings.Contains(got, w) {
				missing = append(missing, w)
			}
		}
		if len(missing) == 0 {
			break
		}
	}
	for _, w := range missing {
		t.Errorf("the X server never saw %q\n---\n%.1200s", w, got[:min(len(got), 1200)])
	}
	c.Revoke("test over")
}
