package ops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// Durable jobs. A job is a process the HOST owns, not the connection: it is started by a small
// supervisor (this same binary run as `jarvis-host job-run <dir>`), writes its output straight to a
// file, and records how it ended. If the connection drops, or even the host app restarts, the job
// keeps running and Jarvis picks it up again by id: status, output from a byte cursor, stdin, signal,
// wait. Nothing about a job is lost on a reconnect.
//
// Folder per job: <config>/jobs/<id>/{spec.json, state.json, out.log, stdin.log}.
// out.log has stdout and stderr interleaved (as the process wrote them).

const (
	jobRetention   = 7 * 24 * time.Hour
	maxOutputChunk = 1 << 20
	defOutputChunk = 64 << 10
	maxWaitS       = 300.0
)

// JobSpec is what a job runs. Persisted as spec.json.
type JobSpec struct {
	ID       string            `json:"id"`
	Key      string            `json:"key,omitempty"` // idempotency key: same key = same job
	Command  string            `json:"command,omitempty"`
	Argv     []string          `json:"argv,omitempty"` // run directly, no shell
	Cwd      string            `json:"cwd,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	TimeoutS float64           `json:"timeout_s,omitempty"` // 0 = no limit
	Elevate  bool              `json:"elevate,omitempty"`   // ask the OS for admin rights (the person there answers)
	Created  time.Time         `json:"created"`
}

// JobState is written by the supervisor. Persisted as state.json.
type JobState struct {
	State     string     `json:"state"` // starting | running | exited | lost
	SupPID    int        `json:"sup_pid,omitempty"`
	PID       int        `json:"pid,omitempty"`
	Started   time.Time  `json:"started,omitempty"`
	Ended     *time.Time `json:"ended,omitempty"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Signal    string     `json:"signal,omitempty"`
	TimedOut  bool       `json:"timed_out,omitempty"`
	StartFail string     `json:"error,omitempty"`
}

// Jobs manages the jobs of one host.
type Jobs struct {
	Dir string // <config>/jobs
	Exe string // the program to run as supervisor (default: this binary)

	mu sync.Mutex
}

// NewJobs makes a manager rooted at <configDir>/jobs and removes jobs that finished long ago.
func NewJobs(configDir string) *Jobs {
	j := &Jobs{Dir: filepath.Join(configDir, "jobs")}
	_ = os.MkdirAll(j.Dir, 0o700)
	j.prune()
	return j
}

func (j *Jobs) exe() (string, error) {
	if j.Exe != "" {
		return j.Exe, nil
	}
	return os.Executable()
}

func (j *Jobs) path(id string, name ...string) string {
	return filepath.Join(append([]string{j.Dir, id}, name...)...)
}

func validID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'f' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func readJSON(path string, into any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// --- start ----------------------------------------------------------------------------------

type jobStartArgs struct {
	Command  string            `json:"command"`
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd"`
	Env      map[string]string `json:"env"`
	Stdin    string            `json:"stdin"`
	TimeoutS float64           `json:"timeout_s"`
	Key      string            `json:"key"`
	Elevate  bool              `json:"elevate"`
}

// Start launches a job and returns at once.
func (j *Jobs) Start(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobStartArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Command) == "" && len(a.Argv) == 0 {
		return nil, errors.New("give a command or an argv")
	}
	cwd := expandHome(a.Cwd)
	if cwd != "" {
		if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
			return nil, errors.New("working directory does not exist: " + cwd)
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if a.Key != "" { // a retried request must not run twice
		if id := j.findKey(a.Key); id != "" {
			res, err := j.status(id)
			if err == nil {
				res["existing"] = true
			}
			return res, err
		}
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	if err := os.MkdirAll(j.path(id), 0o700); err != nil {
		return nil, err
	}
	spec := JobSpec{ID: id, Key: a.Key, Command: a.Command, Argv: a.Argv, Cwd: cwd, Env: a.Env, TimeoutS: a.TimeoutS, Elevate: a.Elevate, Created: time.Now()}
	if err := writeJSONAtomic(j.path(id, "spec.json"), spec); err != nil {
		return nil, err
	}
	for _, f := range []string{"out.log", "stdin.log"} {
		if err := os.WriteFile(j.path(id, f), nil, 0o600); err != nil {
			return nil, err
		}
	}
	if a.Stdin != "" {
		if err := os.WriteFile(j.path(id, "stdin.log"), []byte(a.Stdin), 0o600); err != nil {
			return nil, err
		}
	}
	exe, err := j.exe()
	if err != nil {
		return nil, err
	}
	_ = writeJSONAtomic(j.path(id, "state.json"), JobState{State: "starting"}) // before the supervisor writes its own
	cmd := exec.Command(exe, "job-run", j.path(id))
	detachSupervisor(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("could not start the job supervisor: %w", err)
	}
	_ = cmd.Process.Release() // not our child any more: it outlives this app
	// wait briefly for the process to be running, so the answer carries a pid (or the failure)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var st JobState
		if readJSON(j.path(id, "state.json"), &st) == nil && st.State != "starting" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	return j.status(id)
}

func (j *Jobs) findKey(key string) string {
	ents, _ := os.ReadDir(j.Dir)
	for _, e := range ents {
		var spec JobSpec
		if readJSON(j.path(e.Name(), "spec.json"), &spec) == nil && spec.Key == key {
			return spec.ID
		}
	}
	return ""
}

// --- status ---------------------------------------------------------------------------------

func (j *Jobs) load(id string) (JobSpec, JobState, error) {
	var spec JobSpec
	var st JobState
	if !validID(id) {
		return spec, st, errors.New("unknown job " + id)
	}
	if err := readJSON(j.path(id, "spec.json"), &spec); err != nil {
		return spec, st, errors.New("unknown job " + id)
	}
	_ = readJSON(j.path(id, "state.json"), &st)
	if st.State == "starting" || st.State == "running" {
		// supervisor gone and process gone, no exit recorded: the machine rebooted or it was killed hard
		young := st.State == "starting" && time.Since(spec.Created) < 15*time.Second
		if !young && !pidAlive(st.SupPID) && !pidAlive(st.PID) {
			now := time.Now()
			st.State, st.Ended = "lost", &now
			if st.StartFail == "" {
				st.StartFail = "the job stopped without recording how it ended (machine restarted or process killed hard)"
			}
			_ = writeJSONAtomic(j.path(id, "state.json"), st)
		}
	}
	return spec, st, nil
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	ok, err := process.PidExists(int32(pid))
	return err == nil && ok
}

func describe(spec JobSpec, st JobState, size int64) Result {
	r := Result{"id": spec.ID, "state": st.State, "done": st.State == "exited" || st.State == "lost",
		"command": spec.Command, "cwd": spec.Cwd, "created": spec.Created.Format(time.RFC3339), "output_size": size}
	if len(spec.Argv) > 0 {
		r["argv"] = spec.Argv
	}
	if st.PID > 0 {
		r["pid"] = st.PID
	}
	if !st.Started.IsZero() {
		r["started"] = st.Started.Format(time.RFC3339)
	}
	if st.Ended != nil {
		r["ended"] = st.Ended.Format(time.RFC3339)
	}
	if st.ExitCode != nil {
		r["exit_code"] = *st.ExitCode
	}
	if st.Signal != "" {
		r["signal"] = st.Signal
	}
	if st.TimedOut {
		r["timed_out"] = true
	}
	if st.StartFail != "" {
		r["error"] = st.StartFail
	}
	return r
}

func (j *Jobs) status(id string) (Result, error) {
	spec, st, err := j.load(id)
	if err != nil {
		return nil, err
	}
	var size int64
	if fi, err := os.Stat(j.path(id, "out.log")); err == nil {
		size = fi.Size()
	}
	return describe(spec, st, size), nil
}

type jobIDArgs struct {
	ID string `json:"id"`
}

// Status reports one job.
func (j *Jobs) Status(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobIDArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	return j.status(a.ID)
}

// List reports every job on this host, newest first.
func (j *Jobs) List(_ context.Context, _ Sender, _ string, _ json.RawMessage) (Result, error) {
	ents, _ := os.ReadDir(j.Dir)
	rows := []Result{}
	for _, e := range ents {
		if r, err := j.status(e.Name()); err == nil {
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(a, b int) bool { return rows[a]["created"].(string) > rows[b]["created"].(string) })
	return Result{"jobs": rows}, nil
}

// --- output ---------------------------------------------------------------------------------

type jobOutputArgs struct {
	ID       string  `json:"id"`
	Since    int64   `json:"since"`     // byte cursor; negative = that many bytes from the end
	Max      int     `json:"max"`       // bytes to return (default 64 KB, at most 1 MB)
	TimeoutS float64 `json:"timeout_s"` // job.wait only
}

func (j *Jobs) output(id string, since int64, max int) (Result, error) {
	spec, st, err := j.load(id)
	if err != nil {
		return nil, err
	}
	if max <= 0 {
		max = defOutputChunk
	}
	max = min(max, maxOutputChunk)
	f, err := os.Open(j.path(id, "out.log"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := fi.Size()
	if since < 0 {
		since = max64(0, size+since)
	}
	if since > size {
		since = size
	}
	buf := make([]byte, min(int64(max), size-since))
	n, _ := f.ReadAt(buf, since)
	buf = buf[:n]
	res := describe(spec, st, size)
	res["offset"] = since
	res["next"] = since + int64(n)
	res["data"] = utf8(buf)
	res["more"] = since+int64(n) < size
	return res, nil
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// Output returns output from a byte cursor. Call again with "next" to continue; it is safe to
// repeat a call after a dropped connection.
func (j *Jobs) Output(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobOutputArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	return j.output(a.ID, a.Since, a.Max)
}

// Wait blocks until the job finishes or timeout_s passes (default 30 s, at most 300 s), then
// returns the output from the cursor. Call it in a loop for a long job.
func (j *Jobs) Wait(ctx context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobOutputArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	t := a.TimeoutS
	if t <= 0 {
		t = 30
	}
	t = min(t, maxWaitS)
	deadline := time.Now().Add(time.Duration(t * float64(time.Second)))
	for {
		_, st, err := j.load(a.ID)
		if err != nil {
			return nil, err
		}
		done := st.State == "exited" || st.State == "lost"
		if done || time.Now().After(deadline) || ctx.Err() != nil {
			res, err := j.output(a.ID, a.Since, a.Max)
			if err == nil {
				res["wait_timed_out"] = !done
			}
			return res, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// --- stdin and signals ------------------------------------------------------------------------

type jobStdinArgs struct {
	ID   string `json:"id"`
	Data string `json:"data"`
	EOF  bool   `json:"eof"`
}

// WriteStdin appends to the job's standard input (the supervisor feeds it to the process).
func (j *Jobs) WriteStdin(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobStdinArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	_, st, err := j.load(a.ID)
	if err != nil {
		return nil, err
	}
	if st.State == "exited" || st.State == "lost" {
		return nil, errors.New("the job has already ended")
	}
	if a.Data != "" {
		f, err := os.OpenFile(j.path(a.ID, "stdin.log"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = io.WriteString(f, a.Data)
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	if a.EOF {
		if err := os.WriteFile(j.path(a.ID, "stdin.eof"), nil, 0o600); err != nil {
			return nil, err
		}
	}
	return Result{"id": a.ID, "written": len(a.Data), "eof": a.EOF}, nil
}

type jobSignalArgs struct {
	ID     string `json:"id"`
	Signal string `json:"signal"` // INT, TERM (default) or KILL
}

// Signal stops a job (the whole process tree).
func (j *Jobs) Signal(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobSignalArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	_, st, err := j.load(a.ID)
	if err != nil {
		return nil, err
	}
	if st.State != "running" || st.PID == 0 {
		return nil, errors.New("the job is not running (state: " + st.State + ")")
	}
	sig := strings.ToUpper(strings.TrimPrefix(strings.ToUpper(a.Signal), "SIG"))
	if sig == "" {
		sig = "TERM"
	}
	if sig != "INT" && sig != "TERM" && sig != "KILL" {
		return nil, errors.New("signal must be INT, TERM or KILL")
	}
	if err := signalTree(st.PID, sig); err != nil {
		return nil, err
	}
	return Result{"id": a.ID, "signal": sig}, nil
}

// Remove deletes a finished job and its output.
func (j *Jobs) Remove(_ context.Context, _ Sender, _ string, raw json.RawMessage) (Result, error) {
	var a jobIDArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	_, st, err := j.load(a.ID)
	if err != nil {
		return nil, err
	}
	if st.State == "starting" || st.State == "running" {
		return nil, errors.New("the job is still running: signal it first")
	}
	return Result{"id": a.ID, "removed": true}, os.RemoveAll(j.path(a.ID))
}

func (j *Jobs) prune() {
	ents, _ := os.ReadDir(j.Dir)
	for _, e := range ents {
		var st JobState
		if readJSON(j.path(e.Name(), "state.json"), &st) == nil && st.Ended != nil && time.Since(*st.Ended) > jobRetention {
			_ = os.RemoveAll(j.path(e.Name()))
		}
	}
}
