package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	srv  *httptest.Server
	pub  string
	exe  string
	priv ed25519.PrivateKey
}

// fakeRelease builds a fake release server. mutate can break it (bad signature, wrong checksum, ...).
func fakeRelease(t *testing.T, version, says string, mutate func(sums *string, sig *string, bin *[]byte)) *fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("#!/bin/sh\necho " + says + "\n")
	sum := sha256.Sum256(bin)
	sums := hex.EncodeToString(sum[:]) + "  " + AssetName() + "\n"
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sums)))
	if mutate != nil {
		mutate(&sums, &sig, &bin)
	}
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"tag_name": "v" + version, "assets": []map[string]string{
			{"name": AssetName(), "browser_download_url": srv.URL + "/bin"},
			{"name": "SHA256SUMS", "browser_download_url": srv.URL + "/sums"},
			{"name": "SHA256SUMS.sig", "browser_download_url": srv.URL + "/sig"},
		}})
	})
	mux.HandleFunc("/bin", func(w http.ResponseWriter, r *http.Request) { w.Write(bin) })
	mux.HandleFunc("/sums", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sums)) })
	mux.HandleFunc("/sig", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sig)) })
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	exe := filepath.Join(t.TempDir(), "jarvis-host")
	os.WriteFile(exe, []byte("#!/bin/sh\necho 0.1.0\n"), 0o755)
	return &fixture{srv: srv, pub: base64.StdEncoding.EncodeToString(pub), exe: exe, priv: priv}
}

func (f *fixture) updater(current string) *Updater {
	return &Updater{Source: f.srv.URL + "/latest", Current: current, Exe: f.exe, Key: f.pub}
}

func runExe(t *testing.T, exe string) string {
	t.Helper()
	out, err := exec.Command(exe).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestSignedUpdateIsAppliedAndTheOldOneKept(t *testing.T) {
	f := fakeRelease(t, "0.2.0", "0.2.0", nil)
	u := f.updater("0.1.0")
	chk, err := u.Check(context.Background())
	if err != nil || !chk.Available || chk.Latest != "0.2.0" {
		t.Fatalf("check: %+v %v", chk, err)
	}
	res, err := u.Apply(context.Background())
	if err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if runExe(t, f.exe) != "0.2.0" || runExe(t, f.exe+".old") != "0.1.0" {
		t.Fatal("the new program is not in place or the old one was not kept")
	}
	if err := u.Rollback(); err != nil || runExe(t, f.exe) != "0.1.0" {
		t.Fatalf("rollback: %v", err)
	}
}

func TestUpdatesThatAreNotSignedByTheOwnerAreRefused(t *testing.T) {
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	cases := map[string]func(sums *string, sig *string, bin *[]byte){
		"wrong signature":  func(s *string, g *string, b *[]byte) { *g = base64.StdEncoding.EncodeToString(make([]byte, 64)) },
		"no signature":     func(s *string, g *string, b *[]byte) { *g = "" },
		"sums tampered":    func(s *string, g *string, b *[]byte) { *s = strings.Replace(*s, "a", "b", 1) + "x" },
		"binary tampered":  func(s *string, g *string, b *[]byte) { *b = []byte("#!/bin/sh\necho 0.2.0\n# evil\n") },
		"claims wrong ver": nil,
	}
	for name, mutate := range cases {
		says := "0.2.0"
		if name == "claims wrong ver" {
			says = "9.9.9"
		}
		f := fakeRelease(t, "0.2.0", says, mutate)
		before, _ := os.ReadFile(f.exe)
		_, err := f.updater("0.1.0").Apply(context.Background())
		if err == nil {
			t.Errorf("%s: must be refused", name)
		}
		after, _ := os.ReadFile(f.exe)
		if string(before) != string(after) {
			t.Errorf("%s: the program on disk was changed", name)
		}
	}
	// a build with a different key than the release was signed with
	f := fakeRelease(t, "0.2.0", "0.2.0", nil)
	u := f.updater("0.1.0")
	u.Key = base64.StdEncoding.EncodeToString(other)
	if _, err := u.Apply(context.Background()); err == nil || !strings.Contains(err.Error(), "NOT signed") {
		t.Fatalf("a release signed by another key must be refused: %v", err)
	}
	// only a person typing --allow-unsigned can override
	u.AllowUnsigned = true
	if res, err := u.Apply(context.Background()); err != nil || !res.Applied {
		t.Fatalf("explicit override: %v", err)
	}
}

func TestNothingToDoWhenCurrent(t *testing.T) {
	f := fakeRelease(t, "0.2.0", "0.2.0", nil)
	res, err := f.updater("0.2.0").Apply(context.Background())
	if err != nil || res.Applied || res.Note != "already up to date" {
		t.Fatalf("%+v %v", res, err)
	}
	if !Newer("0.2.0", "0.2.0-dev") || Newer("0.1.9", "0.2.0") || !Newer("v1.0.0", "0.9.9") || Newer("0.2.0-dev", "0.2.0") {
		t.Fatal("version order")
	}
}

func TestAnUpdateThatNeverProvesItselfIsRolledBack(t *testing.T) {
	dir := t.TempDir()
	if p, rb := OnStart(dir); p != nil || rb {
		t.Fatal("no pending update: nothing to do")
	}
	MarkPending(dir, "0.1.0", "0.2.0")
	for i := 1; i <= 3; i++ {
		if _, rb := OnStart(dir); rb {
			t.Fatalf("start %d: too early to give up", i)
		}
	}
	if _, rb := OnStart(dir); !rb {
		t.Fatal("after three failed starts the old version must come back")
	}
	if StillPending(dir) {
		t.Fatal("the marker must be cleared once decided")
	}
	MarkPending(dir, "0.1.0", "0.2.0")
	p, _ := OnStart(dir)
	if Overdue(p) {
		t.Fatal("just applied is not overdue")
	}
	p.Applied = time.Now().Add(-10 * time.Minute)
	if !Overdue(p) {
		t.Fatal("ten minutes without proving itself is overdue")
	}
	Proven(dir)
	if StillPending(dir) {
		t.Fatal("proven: marker removed")
	}
}
