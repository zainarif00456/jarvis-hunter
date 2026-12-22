// Package update keeps the host app current by itself, and refuses anything that is not signed by
// the owner. A release is a set of files: jarvis-host-<os>-<arch>[.exe], SHA256SUMS and
// SHA256SUMS.sig (an ed25519 signature of SHA256SUMS made with the owner's release key). The app
// checks the signature with the PUBLIC key built into it, then the SHA-256 of the file, then runs the
// new program once to check it starts, keeps the old one, swaps, and restarts itself. If the new
// version does not come up and connect, the old one is put back.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// PublicKey is the owner's release-signing public key (base64). Override at build time with
// -ldflags "-X github.com/jarvis-support/host/internal/update.PublicKey=...".
var PublicKey = "RvlYlq8BpxZ3RhojN/WYshjGtKs87TyBy4eMInd57dE="

// DefaultSource is where releases are looked up (GitHub's "latest release" API shape).
const DefaultSource = "https://api.github.com/repos/zainarif00456/jarvis-hunter/releases/latest"

type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// Updater checks and applies updates.
type Updater struct {
	Source  string // release API address (default DefaultSource)
	Current string // running version, e.g. 0.2.0
	Exe     string // the program to replace (default: this one)
	Key     string // public key (default PublicKey)
	Client  *http.Client
	// AllowUnsigned lets a release without a valid signature through. Only for a person who typed
	// --allow-unsigned on the command line; never used by the automatic updater.
	AllowUnsigned bool
}

// Result describes what Check found or Apply did.
type Result struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	Applied   bool   `json:"applied,omitempty"`
	Note      string `json:"note,omitempty"`
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 15 * time.Minute}
}

func (u *Updater) exe() (string, error) {
	if u.Exe != "" {
		return u.Exe, nil
	}
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "jarvis-support-host-updater")
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// AssetName is the release file for this computer.
func AssetName() string {
	n := "jarvis-host-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		n += ".exe"
	}
	return n
}

// Newer reports whether version a is newer than b ("0.2.0" > "0.1.0"; "0.2.0" > "0.2.0-dev").
func Newer(a, b string) bool {
	pa, da := parse(a)
	pb, db := parse(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return db && !da // a release beats a dev build of the same number
}

func parse(v string) (n [3]int, dev bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		dev = true
		v = v[:i]
	}
	for i, part := range strings.SplitN(v, ".", 3) {
		n[i], _ = strconv.Atoi(part)
	}
	return n, dev
}

func (u *Updater) latest(ctx context.Context) (release, error) {
	src := u.Source
	if src == "" {
		src = DefaultSource
	}
	raw, err := u.get(ctx, src, 4<<20)
	if err != nil {
		return release{}, err
	}
	var r release
	if err := json.Unmarshal(raw, &r); err != nil || r.Tag == "" {
		return release{}, errors.New("the release information could not be read")
	}
	return r, nil
}

func (r release) asset(name string) string {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL
		}
	}
	return ""
}

// Check looks for a newer release without changing anything.
func (u *Updater) Check(ctx context.Context) (Result, error) {
	r, err := u.latest(ctx)
	if err != nil {
		return Result{Current: u.Current}, err
	}
	res := Result{Current: u.Current, Latest: strings.TrimPrefix(r.Tag, "v")}
	res.Available = Newer(r.Tag, u.Current) && r.asset(AssetName()) != ""
	if Newer(r.Tag, u.Current) && r.asset(AssetName()) == "" {
		res.Note = "the newest release has no build for " + runtime.GOOS + "/" + runtime.GOARCH
	}
	return res, nil
}

// verifySums checks SHA256SUMS against its signature.
func (u *Updater) verifySums(sums, sigB64 []byte) error {
	key := u.Key
	if key == "" {
		key = PublicKey
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		if u.AllowUnsigned {
			return nil
		}
		return errors.New("this build has no valid release key, so it cannot check updates")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB64)))
	if err != nil || len(sigB64) == 0 || !ed25519.Verify(ed25519.PublicKey(pub), sums, sig) {
		if u.AllowUnsigned {
			return nil
		}
		return errors.New("the release is NOT signed by the owner's key: refusing it")
	}
	return nil
}

func wantSum(sums []byte, name string) (string, error) {
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", errors.New(name + " is not in SHA256SUMS")
}

// Apply downloads, verifies and installs the newest release (if newer), keeping the old program as
// <exe>.old. It does NOT restart: the caller does that (Restart) once it is a safe moment.
func (u *Updater) Apply(ctx context.Context) (Result, error) {
	r, err := u.latest(ctx)
	if err != nil {
		return Result{Current: u.Current}, err
	}
	res := Result{Current: u.Current, Latest: strings.TrimPrefix(r.Tag, "v")}
	if !Newer(r.Tag, u.Current) {
		res.Note = "already up to date"
		return res, nil
	}
	name := AssetName()
	binURL, sumsURL, sigURL := r.asset(name), r.asset("SHA256SUMS"), r.asset("SHA256SUMS.sig")
	if binURL == "" || sumsURL == "" {
		return res, errors.New("the release is incomplete (no " + name + " or SHA256SUMS)")
	}
	sums, err := u.get(ctx, sumsURL, 1<<20)
	if err != nil {
		return res, err
	}
	var sig []byte
	if sigURL != "" {
		if sig, err = u.get(ctx, sigURL, 4096); err != nil {
			return res, err
		}
	}
	if err := u.verifySums(sums, sig); err != nil {
		return res, err
	}
	want, err := wantSum(sums, name)
	if err != nil {
		return res, err
	}
	exe, err := u.exe()
	if err != nil {
		return res, err
	}
	tmp := exe + ".new"
	defer os.Remove(tmp)
	body, err := u.get(ctx, binURL, 200<<20)
	if err != nil {
		return res, err
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != want {
		return res, errors.New("the download does not match the signed checksum: refusing it")
	}
	if err := os.WriteFile(tmp, body, 0o755); err != nil {
		return res, err
	}
	// it must at least start and say the version it claims to be
	out, err := exec.CommandContext(ctx, tmp, "version").Output()
	if err != nil || strings.TrimSpace(string(out)) != strings.TrimPrefix(r.Tag, "v") {
		return res, fmt.Errorf("the new program did not start correctly (said %q): refusing it", strings.TrimSpace(string(out)))
	}
	if err := swap(exe, tmp); err != nil {
		return res, err
	}
	res.Applied = true
	return res, nil
}

// swap puts the new file in place and keeps the old one as <exe>.old. Windows allows renaming a
// running program, so the same two renames work there.
func swap(exe, fresh string) error {
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(fresh, exe); err != nil {
		_ = os.Rename(old, exe) // put it back
		return err
	}
	return nil
}

// Rollback puts the previous program back.
func (u *Updater) Rollback() error {
	exe, err := u.exe()
	if err != nil {
		return err
	}
	old := exe + ".old"
	if _, err := os.Stat(old); err != nil {
		return errors.New("there is no previous version to go back to")
	}
	bad := exe + ".bad"
	_ = os.Remove(bad)
	if err := os.Rename(exe, bad); err != nil {
		return err
	}
	if err := os.Rename(old, exe); err != nil {
		_ = os.Rename(bad, exe)
		return err
	}
	return nil
}
