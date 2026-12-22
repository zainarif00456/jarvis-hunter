package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// The filesystem toolkit beyond transfer: stat, read, write, mkdir, move, copy, delete. Paths may
// start with ~. Nothing here limits what Jarvis may touch; the only refusal is deleting a
// filesystem root or the home folder itself in one call (almost certainly a mistake).

func fsPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("no path given")
	}
	abs, err := filepath.Abs(expandHome(p))
	if err != nil {
		return "", err
	}
	return abs, nil
}

func fileInfo(path string, fi os.FileInfo) Result {
	r := Result{"path": path, "name": fi.Name(), "dir": fi.IsDir(), "size": fi.Size(),
		"mode": fi.Mode().String(), "modified": fi.ModTime().Format(time.RFC3339)}
	if fi.Mode()&os.ModeSymlink != 0 {
		if t, err := os.Readlink(path); err == nil {
			r["symlink_to"] = t
		}
	}
	return r
}

type pathArgs struct {
	Path string `json:"path"`
}

// FsStat describes one path ("exists": false instead of an error when it is missing).
func FsStat(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		pathArgs
		Hash bool `json:"hash"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	p, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Result{"path": p, "exists": false}, nil
	}
	if err != nil {
		return nil, err
	}
	r := fileInfo(p, fi)
	r["exists"] = true
	if a.Hash && fi.Mode().IsRegular() {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return nil, err
		}
		r["sha256"] = hex.EncodeToString(h.Sum(nil))
	}
	return r, nil
}

// FsRead returns a slice of a file as text (offset, max bytes; default 64 KB, at most 1 MB).
func FsRead(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		pathArgs
		Offset int64 `json:"offset"`
		Max    int   `json:"max"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	p, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		return nil, errors.New("not a file: " + p)
	}
	if a.Max <= 0 {
		a.Max = defOutputChunk
	}
	a.Max = min(a.Max, maxOutputChunk)
	if a.Offset < 0 {
		a.Offset = max64(0, fi.Size()+a.Offset)
	}
	buf := make([]byte, min(int64(a.Max), max64(0, fi.Size()-a.Offset)))
	n, _ := f.ReadAt(buf, a.Offset)
	return Result{"path": p, "size": fi.Size(), "offset": a.Offset, "next": a.Offset + int64(n),
		"data": utf8(buf[:n]), "more": a.Offset+int64(n) < fi.Size()}, nil
}

// FsWrite writes (or appends) text atomically; mode is octal like "644" (default 644, 755 keeps scripts runnable).
func FsWrite(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		pathArgs
		Data    string `json:"data"`
		Append  bool   `json:"append"`
		Mode    string `json:"mode"`
		Parents bool   `json:"parents"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	p, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	perm := os.FileMode(0o644)
	if a.Mode != "" {
		m, err := strconv.ParseUint(a.Mode, 8, 32)
		if err != nil {
			return nil, errors.New("mode must be octal, like 644")
		}
		perm = os.FileMode(m)
	}
	if a.Parents {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
	}
	if a.Append {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, perm)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if _, err := f.WriteString(a.Data); err != nil {
			return nil, err
		}
		return Result{"path": p, "written": len(a.Data), "appended": true}, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".jarvis-write-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(a.Data); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	_ = os.Chmod(tmp.Name(), perm)
	if err := os.Rename(tmp.Name(), p); err != nil {
		return nil, err
	}
	return Result{"path": p, "written": len(a.Data)}, nil
}

// FsMkdir makes a folder (and its parents).
func FsMkdir(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a pathArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	p, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	return Result{"path": p}, os.MkdirAll(p, 0o755)
}

type fromTo struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Overwrite bool   `json:"overwrite"`
}

func (a fromTo) resolve() (string, string, error) {
	from, err := fsPath(a.From)
	if err != nil {
		return "", "", err
	}
	to, err := fsPath(a.To)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(from); err != nil {
		return "", "", err
	}
	if fi, err := os.Stat(to); err == nil && fi.IsDir() { // into an existing folder
		to = filepath.Join(to, filepath.Base(from))
	}
	if _, err := os.Lstat(to); err == nil && !a.Overwrite {
		return "", "", errors.New("already exists: " + to + " (pass overwrite to replace it)")
	}
	return from, to, nil
}

// FsMove renames or moves (across drives too).
func FsMove(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a fromTo
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	from, to, err := a.resolve()
	if err != nil {
		return nil, err
	}
	if a.Overwrite {
		_ = os.RemoveAll(to)
	}
	if err := os.Rename(from, to); err != nil {
		if err := copyTree(from, to); err != nil {
			return nil, err
		}
		if err := os.RemoveAll(from); err != nil {
			return nil, err
		}
	}
	return Result{"from": from, "to": to}, nil
}

// FsCopy copies a file or a whole folder.
func FsCopy(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a fromTo
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	from, to, err := a.resolve()
	if err != nil {
		return nil, err
	}
	if a.Overwrite {
		_ = os.RemoveAll(to)
	}
	if err := copyTree(from, to); err != nil {
		return nil, err
	}
	return Result{"from": from, "to": to}, nil
}

func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(dst, info.Mode().Perm()|0o700)
		case info.Mode()&os.ModeSymlink != 0:
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(t, dst)
		case info.Mode().IsRegular():
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, in); err != nil {
				out.Close()
				return err
			}
			return out.Close()
		}
		return nil // sockets, devices: skipped
	})
}

// FsDelete removes a file, or a folder with recursive:true.
func FsDelete(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a struct {
		pathArgs
		Recursive bool `json:"recursive"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	p, err := fsPath(a.Path)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	if filepath.Dir(p) == p || (home != "" && p == filepath.Clean(home)) {
		return nil, errors.New("refusing to delete " + p + " in one call: name something inside it")
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Result{"path": p, "deleted": false}, nil
	}
	if err != nil {
		return nil, err
	}
	if fi.IsDir() && !a.Recursive {
		if err := os.Remove(p); err != nil {
			return nil, errors.New("folder is not empty: pass recursive to delete it with everything inside")
		}
	} else if err := os.RemoveAll(p); err != nil {
		return nil, err
	}
	return Result{"path": p, "deleted": true}, nil
}
