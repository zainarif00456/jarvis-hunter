package ops

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The tests re-run this test binary as the job supervisor, exactly as the real app re-runs itself.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "job-run" {
		os.Exit(Supervise(os.Args[2]))
	}
	os.Exit(m.Run())
}

func newJobs(t *testing.T) *Jobs {
	t.Helper()
	j := NewJobs(t.TempDir())
	exe, _ := os.Executable()
	j.Exe = exe
	return j
}

func call(t *testing.T, h func(context.Context, Sender, string, json.RawMessage) (Result, error), args map[string]any) Result {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := h(context.Background(), nil, "x", raw)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func waitDone(t *testing.T, j *Jobs, id string) Result {
	t.Helper()
	for i := 0; i < 20; i++ {
		r := call(t, j.Wait, map[string]any{"id": id, "timeout_s": 5})
		if r["done"] == true {
			return r
		}
	}
	t.Fatal("job did not finish")
	return nil
}

func TestJobRunsAndKeepsOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell syntax")
	}
	j := newJobs(t)
	r := call(t, j.Start, map[string]any{"command": "echo hello; echo oops 1>&2; exit 3"})
	id := r["id"].(string)
	done := waitDone(t, j, id)
	if done["state"] != "exited" || int(done["exit_code"].(int)) != 3 {
		t.Fatalf("bad end: %v", done)
	}
	if d := done["data"].(string); !strings.Contains(d, "hello") || !strings.Contains(d, "oops") {
		t.Fatalf("output lost: %q", d)
	}
}

func TestJobOutputCursorIsRepeatable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell syntax")
	}
	j := newJobs(t)
	id := call(t, j.Start, map[string]any{"command": "printf abcdef"})["id"].(string)
	waitDone(t, j, id)
	a := call(t, j.Output, map[string]any{"id": id, "since": 2, "max": 3})
	if a["data"] != "cde" || a["next"].(int64) != 5 || a["more"] != true {
		t.Fatalf("chunk: %v", a)
	}
	b := call(t, j.Output, map[string]any{"id": id, "since": 2, "max": 3}) // a retry after a drop
	if b["data"] != "cde" {
		t.Fatal("repeat read differs")
	}
	c := call(t, j.Output, map[string]any{"id": id, "since": a["next"]})
	if c["data"] != "f" || c["more"] != false {
		t.Fatalf("rest: %v", c)
	}
	tail := call(t, j.Output, map[string]any{"id": id, "since": -2})
	if tail["data"] != "ef" {
		t.Fatalf("tail: %v", tail)
	}
}

func TestJobSurvivesTheManagerGoingAway(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell syntax")
	}
	j := newJobs(t)
	id := call(t, j.Start, map[string]any{"command": "echo start; sleep 1; echo end"})["id"].(string)
	// a new manager on the same folder = the host app restarted
	j2 := NewJobs(strings.TrimSuffix(j.Dir, "/jobs"))
	j2.Exe = j.Exe
	done := waitDone(t, j2, id)
	if !strings.Contains(done["data"].(string), "end") || done["state"] != "exited" {
		t.Fatalf("job did not complete across a restart: %v", done)
	}
}

func TestJobStdinAndEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cat")
	}
	j := newJobs(t)
	id := call(t, j.Start, map[string]any{"command": "cat", "stdin": "first\n"})["id"].(string)
	call(t, j.WriteStdin, map[string]any{"id": id, "data": "second\n", "eof": true})
	done := waitDone(t, j, id)
	if d := done["data"].(string); d != "first\nsecond\n" {
		t.Fatalf("stdin: %q", d)
	}
}

func TestJobSignalAndTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep")
	}
	j := newJobs(t)
	id := call(t, j.Start, map[string]any{"command": "sleep 60"})["id"].(string)
	call(t, j.Signal, map[string]any{"id": id, "signal": "TERM"})
	done := waitDone(t, j, id)
	if done["signal"] != "TERM" {
		t.Fatalf("signal: %v", done)
	}
	id2 := call(t, j.Start, map[string]any{"command": "sleep 60", "timeout_s": 0.5})["id"].(string)
	d2 := waitDone(t, j, id2)
	if d2["timed_out"] != true {
		t.Fatalf("timeout: %v", d2)
	}
}

func TestJobKeyIsIdempotentAndEnvCwdArgv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	j := newJobs(t)
	dir := t.TempDir()
	a := call(t, j.Start, map[string]any{"argv": []string{"sh", "-c", "echo $FOO; pwd"}, "env": map[string]string{"FOO": "bar"}, "cwd": dir, "key": "k1"})
	b := call(t, j.Start, map[string]any{"argv": []string{"sh", "-c", "echo again"}, "key": "k1"})
	if a["id"] != b["id"] || b["existing"] != true {
		t.Fatalf("retry started a second job: %v %v", a, b)
	}
	done := waitDone(t, j, a["id"].(string))
	d := done["data"].(string)
	if !strings.HasPrefix(d, "bar\n") || !strings.Contains(d, strings.TrimPrefix(dir, "/private")) {
		t.Fatalf("env/cwd: %q", d)
	}
}

func TestJobBadStartAndLost(t *testing.T) {
	j := newJobs(t)
	r := call(t, j.Start, map[string]any{"argv": []string{"/no/such/program"}})
	done := waitDone(t, j, r["id"].(string))
	if done["state"] != "exited" || done["error"] == nil {
		t.Fatalf("start failure not reported: %v", done)
	}
	if _, err := j.Status(context.Background(), nil, "", json.RawMessage(`{"id":"../../etc"}`)); err == nil {
		t.Fatal("path trick accepted")
	}
	// a job whose supervisor vanished without a word is reported lost, not running forever
	id := "deadbeefdeadbeef"
	os.MkdirAll(j.path(id), 0o700)
	writeJSONAtomic(j.path(id, "spec.json"), JobSpec{ID: id, Created: time.Now().Add(-time.Hour)})
	writeJSONAtomic(j.path(id, "state.json"), JobState{State: "running", SupPID: 999999, PID: 999998})
	st := call(t, j.Status, map[string]any{"id": id})
	if st["state"] != "lost" {
		t.Fatalf("lost: %v", st)
	}
}
