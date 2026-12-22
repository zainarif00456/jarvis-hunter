package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceDefinitions(t *testing.T) {
	s := serviceSpec{Exe: "/usr/local/lib/jarvis-support-host/jarvis-host", Home: "/var/lib/jarvis-support-host",
		Server: "https://example.test", Name: `Bob's "PC" 50% (service)`}
	u := systemdUnit(s)
	for _, want := range []string{"User=root", "WantedBy=multi-user.target", "JARVIS_HOST_HOME=/var/lib/jarvis-support-host", `--name "Bob's \"PC\" 50%% (service)"`} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "/home/") {
		t.Error("the service must run a root-owned copy, never a file in someone's home")
	}
	if p := launchdPlist(serviceSpec{Exe: "/x", Home: "/h", Server: "https://a?b=1&c=2", Name: "<n>"}); !strings.Contains(p, "b=1&amp;c=2") || !strings.Contains(p, "&lt;n&gt;") {
		t.Errorf("plist not escaped:\n%s", p)
	}
	// the real tool, when present, must accept the unit
	if _, err := exec.LookPath("systemd-analyze"); err == nil {
		dir := t.TempDir()
		fake := filepath.Join(dir, "jarvis-host")
		os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755)
		s.Exe = fake
		f := filepath.Join(dir, "jarvis-support-host.service")
		os.WriteFile(f, []byte(systemdUnit(s)), 0o644)
		if out, err := exec.Command("systemd-analyze", "verify", f).CombinedOutput(); err != nil || strings.Contains(string(out), "jarvis") && strings.Contains(string(out), "rror") {
			t.Errorf("systemd-analyze verify: %v\n%s", err, out)
		}
	}
}
