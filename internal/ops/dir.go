package ops

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Directory sync building blocks. A folder moves as a tar.gz that is made on one host, carried by the
// ordinary file channel (file.get / file.put, checksummed), and unpacked on the other. dir.manifest
// lets the server send only what changed.

// Entry is one thing in a manifest.
type Entry struct {
	Path    string `json:"path"` // relative, always with /
	Dir     bool   `json:"dir,omitempty"`
	Size    int64  `json:"size"`
	Mode    uint32 `json:"mode"`
	SHA256  string `json:"sha256,omitempty"`
	Link    string `json:"link,omitempty"`
	Updated string `json:"modified,omitempty"`
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func buildManifest(ctx context.Context, root string, hash bool) ([]Entry, error) {
	var out []Entry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.New("cancelled")
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := Entry{Path: filepath.ToSlash(rel), Mode: uint32(info.Mode().Perm()), Updated: info.ModTime().UTC().Format(time.RFC3339)}
		switch {
		case d.IsDir():
			e.Dir = true
		case info.Mode()&os.ModeSymlink != 0:
			e.Link, _ = os.Readlink(p)
		case info.Mode().IsRegular():
			e.Size = info.Size()
			if hash {
				if e.SHA256, err = fileSHA(p); err != nil {
					return err
				}
			}
		default:
			return nil // sockets, devices
		}
		out = append(out, e)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// DirManifest lists a folder with sizes and SHA-256s.
func DirManifest(ctx context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		pathArgs
		Hash *bool `json:"hash"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	root, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, errors.New("not a folder: " + root)
	}
	hash := a.Hash == nil || *a.Hash
	entries, err := buildManifest(ctx, root, hash)
	if err != nil {
		return nil, err
	}
	return Result{"path": root, "entries": entries}, nil
}

// transferDir is where archives wait; it is emptied of old ones on use.
func transferDir() (string, error) {
	d := filepath.Join(os.TempDir(), "jarvis-host-transfer")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	if ents, err := os.ReadDir(d); err == nil {
		for _, e := range ents {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 6*time.Hour {
				os.RemoveAll(filepath.Join(d, e.Name()))
			}
		}
	}
	return d, nil
}

// DirPack makes <archive>.tar.gz of a folder (or of the listed relative files) and says where it is.
func DirPack(ctx context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		pathArgs
		Files []string `json:"files"` // only these (relative); empty = everything
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	root, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, f := range a.Files {
		want[strings.TrimPrefix(filepath.ToSlash(filepath.Clean(f)), "./")] = true
	}
	tmp, err := transferDir()
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(tmp, "pack-*.tar.gz")
	if err != nil {
		return nil, err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	n := 0
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.New("cancelled")
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if len(want) > 0 && !want[slash] {
			if d.IsDir() {
				return nil // its children are checked individually
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		} else if !info.Mode().IsRegular() && !info.IsDir() {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = slash
		if info.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, in)
			in.Close()
			if err != nil {
				return err
			}
		}
		n++
		return nil
	})
	for _, c := range []io.Closer{tw, gz, f} {
		if err := c.Close(); err != nil && walkErr == nil {
			walkErr = err
		}
	}
	if walkErr != nil {
		os.Remove(f.Name())
		return nil, walkErr
	}
	sum, err := fileSHA(f.Name())
	if err != nil {
		return nil, err
	}
	fi, _ := os.Stat(f.Name())
	return Result{"archive": f.Name(), "size": fi.Size(), "sha256": sum, "files": n}, nil
}

// DirUnpack extracts an archive made by DirPack into a folder. Names that escape the folder are refused.
func DirUnpack(ctx context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		Archive string `json:"archive"`
		To      string `json:"to"`
		Keep    bool   `json:"keep_archive"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	to, err := fsPath(a.To)
	if err != nil {
		return nil, err
	}
	if a.Archive == "" {
		return nil, errors.New("no archive given")
	}
	in, err := os.Open(expandHome(a.Archive))
	if err != nil {
		return nil, err
	}
	defer func() {
		in.Close()
		if !a.Keep {
			os.Remove(expandHome(a.Archive))
		}
	}()
	gz, err := gzip.NewReader(in)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	n := 0
	for {
		if ctx.Err() != nil {
			return nil, errors.New("cancelled")
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		name := filepath.FromSlash(strings.TrimSuffix(hdr.Name, "/"))
		dst := filepath.Join(to, name)
		if rel, err := filepath.Rel(to, dst); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(name) {
			return nil, fmt.Errorf("refusing %q: it points outside the folder", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, fs.FileMode(hdr.Mode).Perm()|0o700); err != nil {
				return nil, err
			}
		case tar.TypeSymlink:
			_ = os.Remove(dst)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return nil, err
			}
			if err := os.Symlink(hdr.Linkname, dst); err != nil {
				return nil, err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return nil, err
			}
			tmp, err := os.CreateTemp(filepath.Dir(dst), ".jarvis-unpack-")
			if err != nil {
				return nil, err
			}
			if _, err := io.Copy(tmp, tr); err != nil {
				tmp.Close()
				os.Remove(tmp.Name())
				return nil, err
			}
			tmp.Close()
			_ = os.Chmod(tmp.Name(), fs.FileMode(hdr.Mode).Perm())
			_ = os.Chtimes(tmp.Name(), time.Now(), hdr.ModTime)
			if err := os.Rename(tmp.Name(), dst); err != nil {
				os.Remove(tmp.Name())
				return nil, err
			}
		default:
			continue
		}
		n++
	}
	return Result{"to": to, "files": n}, nil
}

// NetFetch downloads an http(s) address straight onto this host (checked by SHA-256 if given).
func NetFetch(ctx context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		URL       string `json:"url"`
		Path      string `json:"path"`
		SHA256    string `json:"sha256"`
		Overwrite bool   `json:"overwrite"`
		Mode      string `json:"mode"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(a.URL, "https://") && !strings.HasPrefix(a.URL, "http://") {
		return nil, errors.New("only http(s) addresses")
	}
	dst, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dst); err == nil && !a.Overwrite {
		return nil, errors.New("file exists: " + dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 30 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the server answered %s", resp.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".jarvis-fetch-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	tmp.Close()
	if err != nil {
		return nil, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if a.SHA256 != "" && !strings.EqualFold(a.SHA256, sum) {
		return nil, fmt.Errorf("checksum mismatch (got %s); nothing was kept", sum)
	}
	perm := os.FileMode(0o644)
	if a.Mode == "755" {
		perm = 0o755
	}
	_ = os.Chmod(tmp.Name(), perm)
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return nil, err
	}
	return Result{"path": dst, "size": n, "sha256": sum}, nil
}

// DirStage reserves a path on this host where an archive can be uploaded with file.put.
func DirStage(_ context.Context, _ Sender, _ string, _ json.RawMessage) (Result, error) {
	d, err := transferDir()
	if err != nil {
		return nil, err
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return Result{"archive": filepath.Join(d, "in-"+hex.EncodeToString(b)+".tar.gz")}, nil
}
