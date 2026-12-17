package engine

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Run states.
const (
	Running  = "running"
	Finished = "finished" // nothing works on it now; see Outcome
)

// Outcomes of a finished run.
const (
	ReadyForHuman  = "ready-for-human" // the PR passed everything and is labeled
	Pushed         = "pushed"          // like ready-for-human, for a remote without PRs
	Verified       = "verified"        // a dry run passed both gates
	NeedsInfo      = "needs-info"      // the coding agent asks a question
	SetupFailed    = "setup-failed"    // clone, label or check could not be set up
	BaseBroken     = "base-broken"     // the check fails without any change
	CheckFailed    = "check-failed"    // still failing after the allowed fixes
	ReviewBlocked  = "review-blocked"  // still blocked after the allowed fixes
	PublishFailed  = "publish-failed"
	CIFailed       = "ci-failed" // a required check on GitHub failed
	CITimeout      = "ci-timeout"
	Conflict       = "conflict" // the PR conflicts with its base
	ReadyFailed    = "ready-failed"
	PRMoved        = "pr-moved"  // somebody else pushed to the branch
	PRClosed       = "pr-closed" // merged or closed
	AgentFailed    = "agent-failed"
	Cancelled      = "cancelled"
	Interrupted    = "interrupted" // a crash, a reboot, or an agent that died or lost its login
	PipelineChange = "pipeline-changed"
	Unknown        = "unknown"
)

// What Resume does from an outcome.
const (
	entryStart   = "start"
	entryPublish = "publish"
	entryFix     = "fix"
	sameAttempt  = "same"
)

// outcomes says what a caller may do next. `explains` means that the reason
// alone is enough for Revise to work with.
var outcomes = map[string]struct {
	resume           string
	revise, explains bool
}{
	ReadyForHuman:  {revise: true},
	Pushed:         {revise: true},
	Verified:       {resume: entryPublish, revise: true},
	NeedsInfo:      {revise: true},
	SetupFailed:    {resume: sameAttempt},
	BaseBroken:     {resume: entryStart},
	CheckFailed:    {revise: true, explains: true},
	ReviewBlocked:  {revise: true, explains: true},
	PublishFailed:  {resume: entryPublish},
	CIFailed:       {resume: entryPublish, revise: true, explains: true},
	CITimeout:      {resume: entryPublish},
	Conflict:       {revise: true, explains: true},
	ReadyFailed:    {resume: entryPublish},
	PRMoved:        {},
	PRClosed:       {},
	AgentFailed:    {revise: true, explains: true},
	Cancelled:      {resume: sameAttempt, revise: true},
	Interrupted:    {resume: sameAttempt},
	PipelineChange: {revise: true, explains: true},
	Unknown:        {},
}

// Status is everything that a caller needs to decide what to do with a run.
type Status struct {
	ID         string       `json:"id"`
	Key        string       `json:"key"`
	Repo       string       `json:"repo"`
	Title      string       `json:"title"`
	State      string       `json:"state"`
	Step       string       `json:"step,omitempty"` // the step that runs, or the last one
	Outcome    string       `json:"outcome,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	Next       []string     `json:"next"` // commands that can continue the run
	Publish    bool         `json:"publish"`
	PR         string       `json:"pr,omitempty"`
	Head       string       `json:"head,omitempty"` // commit that passed check and review
	Review     *Review      `json:"review,omitempty"`
	Attempt    int          `json:"attempt"`
	Steps      []StepResult `json:"steps"` // of this attempt
	CreatedAt  time.Time    `json:"created_at"`
	StartedAt  time.Time    `json:"started_at"` // of this attempt
	FinishedAt *time.Time   `json:"finished_at,omitempty"`
	Pruned     *Pruned      `json:"pruned,omitempty"`
	Dir        string       `json:"dir"`
}

// Review is the reviewer's last verdict.
type Review struct {
	Verdict  string `json:"verdict"`
	Summary  string `json:"summary"`
	Findings []struct {
		Severity string `json:"severity"`
		File     string `json:"file,omitempty"`
		Line     int    `json:"line,omitempty"`
		Message  string `json:"message"`
	} `json:"findings"`
}

// StepResult is one visit to a step. Outcome is empty while it runs.
type StepResult struct {
	Step    string `json:"step"`
	Outcome string `json:"outcome,omitempty"`
}

// Attempt is one pass through the pipeline: the first delivery, a resume that
// needs a new pass, or a revision.
type Attempt struct {
	Number    int       `json:"number"`
	Entry     string    `json:"entry"`
	Publish   bool      `json:"publish"`
	Feedback  string    `json:"feedback,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// result is the end of an attempt, as the supervisor wrote it.
type result struct {
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
}

func (r run) status() (*Status, error) {
	// The supervisor writes the result before it drops the lock. So look at the
	// lock first: a free lock without a result means that it died.
	return r.statusWhen(r.locked())
}

// statusWhen reports on the run, given whether a supervisor works on it.
func (r run) statusWhen(held bool) (*Status, error) {
	var req Request
	if err := readJSON(r.path("request.json"), &req); err != nil {
		return nil, err
	}
	a, err := r.attempt()
	if err != nil {
		return nil, err
	}
	var first Attempt
	if err := readJSON(r.attemptPath(1, "attempt.json"), &first); err != nil {
		return nil, err
	}
	s := &Status{
		ID: r.id, Key: req.Key, Repo: req.Repo, Title: req.Spec.Title, Next: []string{}, Publish: a.Publish,
		PR: r.gate("pr-url"), Attempt: a.Number, Steps: r.steps(a.Number),
		CreatedAt: first.StartedAt, StartedAt: a.StartedAt, Dir: r.dir,
	}
	if verified := r.gate("verified"); verified != "" && verified == r.gate("reviewed") {
		s.Head = verified
	}
	var review Review
	if readJSON(filepath.Join(r.handoff(), "review-last.json"), &review) == nil {
		s.Review = &review
	}
	s.Step = "setup"
	if len(s.Steps) > 0 {
		s.Step = s.Steps[len(s.Steps)-1].Step
	}

	var end result
	switch err := readJSON(r.attemptPath(a.Number, "result.json"), &end); {
	case err == nil:
		s.Outcome, s.Reason, s.FinishedAt = end.Outcome, end.Reason, &end.FinishedAt
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	case held:
		s.State = Running
		return s, nil
	case exists(r.attemptPath(a.Number, "cancel")):
		s.Outcome = Cancelled
	default:
		s.Outcome, s.Reason = Interrupted, "the supervisor of this run stopped without a result, for example because of a reboot"
	}
	s.State = Finished
	if s.Outcome == Verified {
		s.Next = append(s.Next, "resume --publish")
	} else if outcomes[s.Outcome].resume != "" {
		s.Next = append(s.Next, "resume")
	}
	if outcomes[s.Outcome].revise {
		s.Next = append(s.Next, "revise")
	}
	switch err := readJSON(r.path("pruned.json"), &s.Pruned); {
	case err == nil:
		s.Next = []string{}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	return s, nil
}

// steps reads acp-runner's journal. It leaves out the two steps that only pick
// the entry.
func (r run) steps(attempt int) []StepResult {
	list := []StepResult{}
	f, err := os.Open(r.attemptPath(attempt, "state", "agent.state.jsonl"))
	if err != nil {
		return list
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var event struct{ Event, Step, Outcome string }
		if json.Unmarshal(lines.Bytes(), &event) != nil || event.Step == "enter" || event.Step == "reenter" {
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
	return list
}

func (r run) gate(name string) string {
	data, _ := os.ReadFile(filepath.Join(r.gates(), name))
	return strings.TrimSpace(string(data))
}
