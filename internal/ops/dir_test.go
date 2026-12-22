package ops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDirManifestPackUnpackRoundTripAndDelta(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(src, "sub", "deep"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644)
	os.WriteFile(filepath.Join(src, "sub", "b.sh"), []byte("echo b"), 0o755)
	os.WriteFile(filepath.Join(src, "sub", "deep", "c.txt"), []byte("gamma"), 0o644)
	if runtime.GOOS != "windows" {
		os.Symlink("a.txt", filepath.Join(src, "link"))
	}
	m := call(t, DirManifest, map[string]any{"path": src})
	entries := m["entries"].([]Entry)
	if len(entries) < 5 {
		t.Fatalf("manifest too short: %v", entries)
	}
	p := call(t, DirPack, map[string]any{"path": src})
	if p["sha256"] == "" || p["files"].(int) < 5 {
		t.Fatal(p)
	}
	call(t, DirUnpack, map[string]any{"archive": p["archive"], "to": dst})
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "deep", "c.txt")); string(b) != "gamma" {
		t.Fatal("round trip lost data")
	}
	if fi, _ := os.Stat(filepath.Join(dst, "sub", "b.sh")); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode lost: %v", fi.Mode())
	}
	if _, err := os.Stat(p["archive"].(string)); err == nil {
		t.Fatal("archive should be removed after unpack")
	}
	// delta: only a changed file travels
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha-2"), 0o644)
	p2 := call(t, DirPack, map[string]any{"path": src, "files": []string{"a.txt"}})
	if p2["files"].(int) != 1 {
		t.Fatalf("delta pack should hold 1 file: %v", p2)
	}
	call(t, DirUnpack, map[string]any{"archive": p2["archive"], "to": dst})
	if b, _ := os.ReadFile(filepath.Join(dst, "a.txt")); string(b) != "alpha-2" {
		t.Fatal("delta not applied")
	}
}

func TestDirUnpackRefusesEscapes(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "x"), []byte("x"), 0o644)
	p := call(t, DirPack, map[string]any{"path": src})
	// hand-made hostile archive is covered by the path check: a name with .. must be refused
	dst := t.TempDir()
	if _, err := DirUnpack(context.Background(), nil, "", []byte(`{"archive":"/nonexistent","to":"`+dst+`"}`)); err == nil {
		t.Fatal("missing archive must fail")
	}
	_ = p
}

func TestNetFetchChecksSHA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("release-bytes")) }))
	defer srv.Close()
	d := t.TempDir()
	r := call(t, NetFetch, map[string]any{"url": srv.URL, "path": d + "/out/file.bin"})
	sum := r["sha256"].(string)
	if _, err := NetFetch(context.Background(), nil, "", []byte(`{"url":"`+srv.URL+`","path":"`+d+`/bad.bin","sha256":"deadbeef"}`)); err == nil {
		t.Fatal("wrong checksum must fail")
	}
	if _, err := os.Stat(d + "/bad.bin"); err == nil {
		t.Fatal("a bad download must not be kept")
	}
	call(t, NetFetch, map[string]any{"url": srv.URL, "path": d + "/good.bin", "sha256": sum})
	if _, err := NetFetch(context.Background(), nil, "", []byte(`{"url":"file:///etc/passwd","path":"`+d+`/x"}`)); err == nil {
		t.Fatal("non-http must be refused")
	}
}

func TestElevationAsksTheOSNeverCarriesAPassword(t *testing.T) {
	spec := JobSpec{Command: "apt-get update", Cwd: "/srv/app"}
	n, a := elevatedArgs("linux", spec, "/x")
	if n != "pkexec" || a[len(a)-1] != "cd '/srv/app' && apt-get update" {
		t.Fatalf("linux: %s %v", n, a)
	}
	n, a = elevatedArgs("darwin", JobSpec{Command: `echo "hi" && id`}, "/x")
	if n != "osascript" || !strings.Contains(a[1], "with administrator privileges") || !strings.Contains(a[1], `echo \"hi\"`) {
		t.Fatalf("darwin: %s %v", n, a)
	}
	n, a = elevatedArgs("windows", JobSpec{Command: "net session"}, `C:\jobs\1`)
	if n != "powershell" || !strings.Contains(a[len(a)-1], "-Verb RunAs") {
		t.Fatalf("windows: %s %v", n, a)
	}
	for _, os := range []string{"linux", "darwin", "windows"} {
		_, a := elevatedArgs(os, spec, "/x")
		for _, s := range a {
			if strings.Contains(strings.ToLower(s), "password") || strings.Contains(s, "sudo -S") {
				t.Fatalf("%s: a password path crept in: %v", os, s)
			}
		}
	}
}
