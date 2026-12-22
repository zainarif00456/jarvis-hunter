package ops

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// Supervise is the body of `jarvis-host job-run <job folder>`: it runs one job to its end, feeding
// it stdin from stdin.log and recording how it ended in state.json. It is a separate process so the
// job outlives the connection and even the host app. It returns the process exit code.
func Supervise(dir string) int {
	var spec JobSpec
	if err := readJSON(filepath.Join(dir, "spec.json"), &spec); err != nil {
		return 2
	}
	statePath := filepath.Join(dir, "state.json")
	st := JobState{State: "starting", SupPID: os.Getpid()}
	fail := func(err error) int {
		now := time.Now()
		code := 127
		st.State, st.Ended, st.ExitCode, st.StartFail = "exited", &now, &code, err.Error()
		_ = writeJSONAtomic(statePath, st)
		return 1
	}

	out, err := os.OpenFile(filepath.Join(dir, "out.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(err)
	}
	defer out.Close()

	var cmd *exec.Cmd
	if spec.Elevate {
		cmd = elevatedCommand(spec, dir)
		spec.Cwd = "" // the wrapper changes directory itself, as the elevated user
	} else if len(spec.Argv) > 0 {
		cmd = exec.Command(spec.Argv[0], spec.Argv[1:]...)
	} else {
		cmd = shellCommand(spec.Command)
	}
	cmd.Dir = spec.Cwd
	cmd.Env = os.Environ()
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout, cmd.Stderr = out, out
	prepare(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fail(err)
	}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	st.State, st.PID, st.Started = "running", cmd.Process.Pid, time.Now()
	_ = writeJSONAtomic(statePath, st)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); feedStdin(dir, stdin, stop) }()

	var timedOut bool
	var tmu sync.Mutex
	if spec.TimeoutS > 0 {
		timer := time.AfterFunc(time.Duration(spec.TimeoutS*float64(time.Second)), func() {
			tmu.Lock()
			timedOut = true
			tmu.Unlock()
			killTree(cmd)
		})
		defer timer.Stop()
	}
	waitErr := cmd.Wait()
	close(stop)
	wg.Wait()

	now := time.Now()
	st.State, st.Ended = "exited", &now
	tmu.Lock()
	st.TimedOut = timedOut
	tmu.Unlock()
	code, sig := exitInfo(cmd.ProcessState)
	st.ExitCode, st.Signal = &code, sig
	var ee *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &ee) && cmd.ProcessState == nil {
		st.StartFail = waitErr.Error()
	}
	if err := writeJSONAtomic(statePath, st); err != nil {
		return 1
	}
	return 0
}

// feedStdin copies stdin.log into the process as it grows, until stdin.eof appears (then it closes
// the pipe once everything written so far has gone in) or stop is closed.
func feedStdin(dir string, w io.WriteCloser, stop <-chan struct{}) {
	defer w.Close()
	var off int64
	pump := func() {
		f, err := os.Open(filepath.Join(dir, "stdin.log"))
		if err != nil {
			return
		}
		defer f.Close()
		buf := make([]byte, 32<<10)
		for {
			n, _ := f.ReadAt(buf, off)
			if n == 0 {
				return
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			off += int64(n)
		}
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		pump()
		if _, err := os.Stat(filepath.Join(dir, "stdin.eof")); err == nil {
			pump() // anything written just before the marker
			return
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}
