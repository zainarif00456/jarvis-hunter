package agent

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jarvis-support/host/internal/ops"
)

// The job supervisor is this same binary re-run as `job-run`, so the test binary must answer to it.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "job-run" {
		os.Exit(ops.Supervise(os.Args[2]))
	}
	os.Exit(m.Run())
}

func data(t *testing.T, f *fakeServer, id string) map[string]any {
	t.Helper()
	m := f.result(id)
	if m["ok"] != true {
		t.Fatalf("%s failed: %v", id, m)
	}
	return m["data"].(map[string]any)
}

func TestHostReconnectsOnItsOwnAfterEveryDrop(t *testing.T) {
	f := newFakeServer(t)
	start(t, f, nil)
	for i := 0; i < 3; i++ {
		c := <-f.conns
		c.Close(1001, "network went away") // the server side drops the link
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.hellos)
		f.mu.Unlock()
		if n >= 4 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("host gave up reconnecting after %d connections", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestJobSurvivesADroppedConnectionAndIsCollectedAfterReconnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell syntax")
	}
	f := newFakeServer(t)
	start(t, f, nil)
	c1 := <-f.conns
	req(f, c1, "r1", "job.start", map[string]any{"command": "echo one; sleep 2; echo two", "key": "deploy-1"})
	started := data(t, f, "r1")
	id := started["id"].(string)

	c1.Close(1001, "drop") // connection lost mid-job
	c2 := <-f.conns        // the host dials back by itself

	// retrying the very same start (the server did not see the answer) must not run it twice
	req(f, c2, "r2", "job.start", map[string]any{"command": "echo one; sleep 2; echo two", "key": "deploy-1"})
	again := data(t, f, "r2")
	if again["id"] != id || again["existing"] != true {
		t.Fatalf("retry created a second job: %v", again)
	}
	req(f, c2, "r3", "job.wait", map[string]any{"id": id, "timeout_s": 15})
	done := data(t, f, "r3")
	if done["state"] != "exited" || done["data"] != "one\ntwo\n" {
		t.Fatalf("after reconnect: %v", done)
	}
	req(f, c2, "r4", "job.output", map[string]any{"id": id, "since": 4})
	if data(t, f, "r4")["data"] != "two\n" {
		t.Fatal("cursor read after reconnect")
	}
}

func TestJobStdinAndFsOverTheSocketAndLogHidesSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cat")
	}
	f := newFakeServer(t)
	_, _, cfg := start(t, f, nil)
	c := <-f.conns
	req(f, c, "a", "job.start", map[string]any{"command": "cat"})
	id := data(t, f, "a")["id"].(string)
	req(f, c, "b", "job.stdin", map[string]any{"id": id, "data": "hunter2-secret\n", "eof": true})
	data(t, f, "b")
	req(f, c, "c", "job.wait", map[string]any{"id": id, "timeout_s": 10})
	if data(t, f, "c")["data"] != "hunter2-secret\n" {
		t.Fatal("stdin did not reach the job")
	}
	p := cfg.Dir() + "/fs-test.txt"
	req(f, c, "d", "fs.write", map[string]any{"path": p, "data": "top-secret-contents"})
	data(t, f, "d")
	req(f, c, "e", "fs.read", map[string]any{"path": p})
	if data(t, f, "e")["data"] != "top-secret-contents" {
		t.Fatal("fs.read")
	}
	time.Sleep(200 * time.Millisecond)
	log, _ := os.ReadFile(cfg.Dir() + "/actions.log")
	if strings.Contains(string(log), "hunter2-secret") || strings.Contains(string(log), "top-secret-contents") {
		t.Fatal("the action log kept a secret or file contents")
	}
	if !strings.Contains(string(log), "job.start") || !strings.Contains(string(log), "fs.write") {
		t.Fatalf("the action log should say what happened: %s", log)
	}
}

func TestHelloListsTheOperationsThisHostHas(t *testing.T) {
	f := newFakeServer(t)
	start(t, f, nil)
	<-f.conns
	ops, _ := f.hellos[0]["ops"].([]any)
	have := map[string]bool{}
	for _, o := range ops {
		have[o.(string)] = true
	}
	for _, want := range []string{"exec", "job.start", "job.wait", "fs.delete", "file.put"} {
		if !have[want] {
			t.Errorf("hello does not list %s: %v", want, ops)
		}
	}
}
