package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// runner runs a runbook for the engine. It owns the runner process, what its
// exit means, its diagnostics and the files in its state folder. The engine
// keeps the rest: the run's identity, the lock, cancellation, the outcomes,
// what a caller may do next, and the gates, which the scripts bind to commits.
// See ADR-0014.
type runner interface {
	// run runs a runbook until it ends or ctx is done, and writes the output
	// to job.log. With the state folder of an earlier run, it continues there.
	run(ctx context.Context, job job) ending
	// steps reads the steps that a run visited, in order, from its state
	// folder. A folder without state has none.
	steps(state string) ([]StepResult, error)
}

// job is one run of a runbook.
type job struct {
	runbook   string // file in the pipeline folder
	workspace string // folder the agents and scripts work in
	state     string // the runner's own folder; the same folder continues a run
	env       []string
	log       io.Writer
}

// ending is how a run of a runbook ended, in the engine's terms.
type ending struct {
	kind  endKind
	words string // the runner's last own words, for a reason
}

type endKind int

const (
	endDone    endKind = iota // the runbook reached its end
	endFailed                 // a step failed, or the runner could not run
	endUnknown                // the runner cannot tell what happened
	endChanged                // the runbook changed since the state began, so it cannot continue
	endStopped                // stopped by a signal or a crash; the state can continue
)

// mark names the runner and the format of the state of an attempt. The engine
// writes it into each new attempt and never changes it afterwards.
type mark struct{ backend, stateFormat string }

const (
	acpRunnerBackend = "acp-runner"
	acpRunnerJournal = "acp-runner-journal" // state/agent.state.jsonl
)

// newMark is the runner of every new attempt.
var newMark = mark{acpRunnerBackend, acpRunnerJournal}

// runnerOf returns the runner that can run and read an attempt. An attempt
// without a mark comes from before the marks, and acp-runner ran it with its
// journal.
func (e *Engine) runnerOf(a Attempt) (runner, error) {
	m := mark{a.Runner, a.StateFormat}
	if m == (mark{}) {
		m = mark{acpRunnerBackend, acpRunnerJournal}
	}
	if m == (mark{acpRunnerBackend, acpRunnerJournal}) {
		return acpRunner{pipeline: e.Pipeline}, nil
	}
	return nil, fmt.Errorf("attempt %d was run by %q with the state format %q, which this deliver cannot read", a.Number, a.Runner, a.StateFormat)
}

// acpRunner runs runbooks with the acp-runner of the pipeline folder. It uses
// only its documented interface (ADR-0005): `run`, the exit codes of
// `--state`, and the journal file.
type acpRunner struct{ pipeline string }

func (r acpRunner) run(ctx context.Context, j job) ending {
	cmd := exec.CommandContext(ctx, filepath.Join(r.pipeline, "node_modules", ".bin", "acp-runner"),
		"run", j.runbook, "--cwd", j.workspace, "--state", j.state, "--trace", "off")
	cmd.Dir = r.pipeline // provider commands in the runbooks are relative to this
	cmd.Env = j.env
	tail := &tail{log: j.log}
	cmd.Stdout, cmd.Stderr = tail, tail
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Minute
	// If the supervisor is killed, acp-runner must not go on without it.
	// Pdeathsig follows the thread that started the process; see Supervise.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return ending{endFailed, err.Error()}
	}
	return ending{acpRunnerEnd(cmd.ProcessState.ExitCode()), tail.lastWords()}
}

// acpRunnerEnd reads an exit code of acp-runner. The codes are in its README,
// under --state.
func acpRunnerEnd(code int) endKind {
	switch code {
	case 0:
		return endDone
	case 1:
		return endFailed
	case 2:
		return endUnknown
	case 3:
		return endChanged
	}
	return endStopped // 75, a signal, or a code without a meaning
}

// steps reads acp-runner's journal.
func (acpRunner) steps(state string) ([]StepResult, error) {
	list := []StepResult{}
	f, err := os.Open(filepath.Join(state, "agent.state.jsonl"))
	if err != nil {
		return list, nil // no journal yet, or none any more
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var event struct{ Event, Step, Outcome string }
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue
		}
		switch event.Event {
		case "step_started":
			list = append(list, StepResult{Step: event.Step})
		case "step_completed":
			if n := len(list); n > 0 && list[n-1].Step == event.Step {
				list[n-1].Outcome = event.Outcome
			}
		}
	}
	return list, nil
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
