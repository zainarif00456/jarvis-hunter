package ops

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFsToolkit(t *testing.T) {
	d := t.TempDir()
	w := func(name, data string) { os.WriteFile(filepath.Join(d, name), []byte(data), 0o644) }
	j := newJobs(t)
	_ = j
	hello := call(t, FsWrite, map[string]any{"path": d + "/a/b/x.txt", "data": "hello", "parents": true, "mode": "755"})
	if hello["written"].(int) != 5 {
		t.Fatal(hello)
	}
	fi, _ := os.Stat(d + "/a/b/x.txt")
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v", fi.Mode())
	}
	call(t, FsWrite, map[string]any{"path": d + "/a/b/x.txt", "data": " world", "append": true})
	r := call(t, FsRead, map[string]any{"path": d + "/a/b/x.txt"})
	if r["data"] != "hello world" {
		t.Fatal(r)
	}
	if call(t, FsRead, map[string]any{"path": d + "/a/b/x.txt", "offset": -5})["data"] != "world" {
		t.Fatal("tail")
	}
	st := call(t, FsStat, map[string]any{"path": d + "/a/b/x.txt", "hash": true})
	if st["exists"] != true || st["sha256"] == nil || st["size"].(int64) != 11 {
		t.Fatal(st)
	}
	if call(t, FsStat, map[string]any{"path": d + "/nope"})["exists"] != false {
		t.Fatal("missing should say exists:false")
	}
	call(t, FsCopy, map[string]any{"from": d + "/a", "to": d + "/a2"})
	if b, _ := os.ReadFile(d + "/a2/b/x.txt"); string(b) != "hello world" {
		t.Fatal("copy tree")
	}
	if _, err := FsCopy(context.Background(), nil, "", []byte(`{"from":"`+d+`/a/b/x.txt","to":"`+d+`/a2/b/x.txt"}`)); err == nil {
		t.Fatal("copy over existing must need overwrite")
	}
	call(t, FsMove, map[string]any{"from": d + "/a2", "to": d + "/moved"})
	if _, err := os.Stat(d + "/moved/b/x.txt"); err != nil {
		t.Fatal("move")
	}
	w("f", "1")
	call(t, FsMkdir, map[string]any{"path": d + "/m/n"})
	if _, err := FsDelete(context.Background(), nil, "", []byte(`{"path":"`+d+`/moved"}`)); err == nil {
		t.Fatal("non-empty dir needs recursive")
	}
	call(t, FsDelete, map[string]any{"path": d + "/moved", "recursive": true})
	if _, err := os.Stat(d + "/moved"); err == nil {
		t.Fatal("not deleted")
	}
	if _, err := FsDelete(context.Background(), nil, "", []byte(`{"path":"/","recursive":true}`)); err == nil {
		t.Fatal("root must be refused")
	}
	home, _ := os.UserHomeDir()
	if _, err := FsDelete(context.Background(), nil, "", []byte(`{"path":"~","recursive":true}`)); err == nil {
		t.Fatal("home must be refused", home)
	}
}
