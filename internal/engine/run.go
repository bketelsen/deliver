package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// run is one run folder:
//
//	request.json        what Start got
//	setup.json          base commit, branch and check
//	repo/               the workspace; it has no git remote
//	handoff/  gates/    see pipeline/scripts/lib.sh
//	attempts/<n>/       attempt.json, log, state/ (acp-runner's journal), result.json
//	pruned.json         says that repo/ was removed; see Prune
//	lock                held by the supervisor while it works
type run struct {
	engine *Engine
	id     string
	dir    string
}

func (r run) path(name string) string { return filepath.Join(r.dir, name) }
func (r run) repo() string            { return r.path("repo") }
func (r run) handoff() string         { return r.path("handoff") }
func (r run) gates() string           { return r.path("gates") }
func (r run) attemptPath(n int, name ...string) string {
	return filepath.Join(append([]string{r.path("attempts"), strconv.Itoa(n)}, name...)...)
}

// attempt returns the newest attempt.
func (r run) attempt() (Attempt, error) {
	n := 1
	for exists(r.attemptPath(n+1, "attempt.json")) {
		n++
	}
	var a Attempt
	return a, readJSON(r.attemptPath(n, "attempt.json"), &a)
}

func (r run) newAttempt(a Attempt) error {
	a.StartedAt = time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(r.attemptPath(a.Number), 0o755); err != nil {
		return err
	}
	return writeJSON(r.attemptPath(a.Number, "attempt.json"), a)
}

// locked reports whether a supervisor works on the run.
func (r run) locked() bool {
	f, err := os.Open(r.path("lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// lock takes the run for a new supervisor.
func (r run) lock() (*os.File, error) {
	f, err := os.OpenFile(r.path("lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	// A call to locked holds the lock for an instant, so try for a moment.
	for range 20 {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return f, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	f.Close()
	return nil, refuse("busy", "run %s is running; wait for it or cancel it first", r.id)
}

// next decides, under the lock, how a finished run goes on. The function
// returns the new attempt, or nil to continue the last one.
func (r run) next(decide func(*Status, Attempt) (*Attempt, error)) (*Status, error) {
	lock, err := r.lock()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	s, err := r.statusWhen(false)
	if err != nil {
		return nil, err
	}
	if s.Pruned != nil {
		return nil, refuse("not-allowed", "the workspace of run %s was removed (%s), so it cannot continue; start the work again with a new key", r.id, s.Pruned.Reason)
	}
	last, err := r.attempt()
	if err != nil {
		return nil, err
	}
	a, err := decide(s, last)
	if err != nil {
		return nil, err
	}
	if a != nil {
		a.Number = last.Number + 1
		if err := r.newAttempt(*a); err != nil {
			return nil, err
		}
	} else {
		for _, name := range []string{"result.json", "cancel", "stop.json"} {
			if err := os.RemoveAll(r.attemptPath(last.Number, name)); err != nil {
				return nil, err
			}
		}
	}
	if err := r.supervise(lock); err != nil {
		return nil, err
	}
	return r.status()
}

func (r run) launch() error {
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.supervise(lock)
}

const lockFD = 3

// supervise starts the supervisor process and hands it the lock. The lock
// belongs to the open file, so it stays held when this process closes its copy.
func (r run) supervise(lock *os.File) error {
	a, err := r.attempt()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(r.attemptPath(a.Number, "log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	command := append(append([]string{}, r.engine.Supervisor...), r.id)
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.ExtraFiles = []*os.File{lock} // becomes lockFD
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // no zombie if this process lives on
	return os.WriteFile(r.path("pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
}

// cancel stops the supervisor and waits until it is gone.
func (r run) cancel(attempt int) error {
	if err := os.WriteFile(r.attemptPath(attempt, "cancel"), nil, 0o644); err != nil {
		return err
	}
	data, err := os.ReadFile(r.path("pid"))
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		return err
	}
	// The lock is held, so the process ID is still the supervisor's.
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if !r.locked() {
			return nil
		}
	}
	return fmt.Errorf("run %s did not stop within 90 seconds; its supervisor is process %d", r.id, pid)
}

// Supervise works on the newest attempt of a run until it ends. Only the
// supervisor process calls it.
func (e *Engine) Supervise(id string) error {
	syscall.CloseOnExec(lockFD) // the agents must not keep the lock alive
	runtime.LockOSThread()      // Pdeathsig below follows the thread, not the process
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	r := e.run(id)
	a, err := r.attempt()
	if err != nil {
		return err
	}
	outcome, reason := r.work(ctx, a)
	fmt.Printf("deliver: %s %s\n", outcome, reason)
	return writeJSON(r.attemptPath(a.Number, "result.json"), result{
		Outcome: outcome, Reason: truncate(reason, 8000), FinishedAt: time.Now().UTC().Truncate(time.Second),
	})
}

func (r run) work(ctx context.Context, a Attempt) (outcome, reason string) {
	stopped := func(reason string) (string, string) {
		if exists(r.attemptPath(a.Number, "cancel")) {
			return Cancelled, ""
		}
		return Interrupted, reason
	}
	if err := r.prepare(ctx, a); err != nil {
		if ctx.Err() != nil {
			return stopped("stopped by a signal")
		}
		var known *Error
		if errors.As(err, &known) {
			return known.Code, known.Message
		}
		return SetupFailed, err.Error()
	}
	env, err := r.env(ctx, a)
	if err != nil {
		return SetupFailed, err.Error()
	}

	code, last := r.engine.acpRunner(ctx, os.Stdout, "deliver.yaml", r.repo(), r.attemptPath(a.Number, "state"), env)
	switch code {
	case 0:
		switch {
		case !a.Publish:
			return Verified, ""
		case r.gate("pr-url") == "":
			return Pushed, ""
		}
		return ReadyForHuman, ""
	case 1:
		var stop struct{ Outcome, Reason string }
		_ = readJSON(r.attemptPath(a.Number, "stop.json"), &stop)
		// A step that an agent crashed in leaves the note of an earlier step.
		step := ""
		if steps := r.steps(a.Number); len(steps) > 0 {
			step = steps[len(steps)-1].Step
		}
		agentStep := step == "code" || step == "fix" || step == "review"
		if stop.Outcome == "" || agentStep && stop.Outcome != NeedsInfo && stop.Outcome != AgentFailed {
			return AgentFailed, fmt.Sprintf("step %s: %s", step, last)
		}
		return stop.Outcome, stop.Reason
	case 2:
		return Unknown, last
	case 3:
		return PipelineChange, "the runbook or its inputs changed while this attempt was stopped, so it cannot continue where it was"
	}
	return stopped(last)
}

// acpRunner runs a runbook and returns the exit code with the runner's last
// own words. Its exit codes are in acp-runner's README, under --state.
func (e *Engine) acpRunner(ctx context.Context, log io.Writer, runbook, workspace, state string, env []string) (int, string) {
	cmd := exec.CommandContext(ctx, filepath.Join(e.Pipeline, "node_modules", ".bin", "acp-runner"),
		"run", runbook, "--cwd", workspace, "--state", state, "--trace", "off")
	cmd.Dir = e.Pipeline // provider commands in the runbooks are relative to this
	cmd.Env = env
	tail := &tail{log: log}
	cmd.Stdout, cmd.Stderr = tail, tail
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Minute
	// If the supervisor is killed, acp-runner must not go on without it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return 1, err.Error()
	}
	return cmd.ProcessState.ExitCode(), tail.lastWords()
}

// tail passes output on to the log and keeps the end of it.
type tail struct {
	log io.Writer
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if extra := len(t.buf) - 16<<10; extra > 0 {
		t.buf = append(t.buf[:0], t.buf[extra:]...)
	}
	return t.log.Write(p)
}

// lastWords returns what follows the last "[runner]" that is not routine.
func (t *tail) lastWords() string {
	for _, word := range []string{"failed: ", "stopped: ", "unknown: ", "refused state: ", ""} {
		if i := bytes.LastIndex(t.buf, []byte("[runner] "+word)); i >= 0 {
			return strings.TrimSpace(string(t.buf[i+len("[runner] "):]))
		}
	}
	return strings.TrimSpace(string(t.buf))
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "\n[truncated]"
}
