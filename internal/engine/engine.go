// Package engine runs fixed delivery pipelines: a spec goes in, and a verified,
// reviewed commit or pull request comes out. It decides nothing about what to
// build. A caller, such as cmd/deliver or a network listener, starts runs and
// reacts to their outcomes.
//
// A run is a folder, and the folder is the only state. A separate supervisor
// process works on each run and holds its lock, so a run outlives its caller,
// and a run whose supervisor died is found by its free lock.
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Engine finds the pipeline and the runs on disk.
type Engine struct {
	Pipeline string // folder with deliver.yaml, the scripts and node_modules
	Runs     string // folder with one folder for each run
	// Supervisor is the command that calls Supervise for the run ID that is
	// appended to it.
	Supervisor []string
}

// Error is a request that the engine refused. Code is stable.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func refuse(code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Spec is the work to do. Whoever writes it owns the scope.
type Spec struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Acceptance  []string `json:"acceptance"`
	OutOfScope  []string `json:"out_of_scope"`
	Issue       int      `json:"issue,omitempty"`
}

func (s Spec) validate() error {
	var problems []string
	if strings.TrimSpace(s.Title) == "" || strings.Contains(s.Title, "\n") {
		problems = append(problems, "title must be one line of text")
	}
	if strings.TrimSpace(s.Description) == "" {
		problems = append(problems, "description must not be empty")
	}
	if len(s.Acceptance) == 0 || slices.ContainsFunc(s.Acceptance, func(a string) bool { return strings.TrimSpace(a) == "" }) {
		problems = append(problems, "acceptance must list at least one statement, and none may be empty")
	}
	if s.Issue < 0 {
		problems = append(problems, "issue must be a positive number")
	}
	if problems != nil {
		return refuse("invalid-spec", "invalid spec: %s", strings.Join(problems, "; "))
	}
	return nil
}

// Request is what Start needs. It does not change after the run exists.
type Request struct {
	Key              string `json:"key"`  // same key, same run; default: derived from the rest
	Repo             string `json:"repo"` // owner/name, a git URL, or a local checkout
	Base             string `json:"base,omitempty"`
	Spec             Spec   `json:"spec"`
	Check            string `json:"check,omitempty"`
	CheckTimeout     string `json:"check_timeout"`
	CITimeout        string `json:"ci_timeout"`
	ReadyLabel       string `json:"ready_label"`
	SkipBaseline     bool   `json:"skip_baseline,omitempty"`
	AllowGateChanges bool   `json:"allow_gate_changes,omitempty"`
	Publish          bool   `json:"publish"`
}

// identity is the part of a request that makes two requests the same work.
func (r Request) identity() string {
	r.Key, r.Publish = "", false
	data, _ := json.Marshal(r)
	return digest(string(data))
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

var duration = regexp.MustCompile(`^[1-9][0-9]*[smh]$`)

// Start creates the run for a request and begins to work on it. If the run
// already exists, Start changes nothing and returns its status; created is
// false.
func (e *Engine) Start(req Request) (status *Status, created bool, err error) {
	if err := req.Spec.validate(); err != nil {
		return nil, false, err
	}
	if req.Repo == "" {
		return nil, false, refuse("invalid-request", "repo is required")
	}
	for _, d := range []string{req.CheckTimeout, req.CITimeout} {
		if !duration.MatchString(d) {
			return nil, false, refuse("invalid-request", "time limit %q needs a number with s, m or h, for example 90m", d)
		}
	}
	if req.Repo, err = canonicalRepo(req.Repo); err != nil {
		return nil, false, err
	}
	if req.Key == "" {
		req.Key = "auto:" + req.identity()
	}

	// The ID comes from the key, and a rename is atomic. So of two callers with
	// the same key, one creates the run and the other finds it.
	id := slug(req.Repo) + "-" + digest(req.Repo + "\n" + req.Key)[:10]
	r := e.run(id)
	if _, err := os.Stat(r.dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(e.Runs, 0o755); err != nil {
			return nil, false, err
		}
		tmp, err := os.MkdirTemp(e.Runs, ".new-")
		if err != nil {
			return nil, false, err
		}
		defer os.RemoveAll(tmp)
		draft := run{engine: e, id: id, dir: tmp}
		for _, dir := range []string{draft.handoff(), draft.gates()} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, false, err
			}
		}
		if err := errors.Join(
			writeJSON(draft.path("request.json"), req),
			writeJSON(filepath.Join(draft.handoff(), "spec.json"), req.Spec),
			draft.newAttempt(Attempt{Number: 1, Entry: entryStart, Publish: req.Publish}),
		); err != nil {
			return nil, false, err
		}
		if err := os.Rename(tmp, r.dir); err == nil {
			if err := r.launch(); err != nil {
				return nil, false, err
			}
			status, err = r.status()
			return status, true, err
		} else if _, statErr := os.Stat(r.dir); statErr != nil {
			return nil, false, err
		}
	}

	var existing Request
	if err := readJSON(r.path("request.json"), &existing); err != nil {
		return nil, false, err
	}
	if existing.identity() != req.identity() {
		return nil, false, refuse("key-conflict", "key %q already belongs to run %s, which has a different request", req.Key, id)
	}
	status, err = r.status()
	return status, false, err
}

// Status reports on one run.
func (e *Engine) Status(id string) (*Status, error) {
	r, err := e.find(id)
	if err != nil {
		return nil, err
	}
	return r.status()
}

// List reports on all runs, newest first.
func (e *Engine) List() ([]*Status, error) {
	entries, err := os.ReadDir(e.Runs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	list := []*Status{}
	for _, entry := range entries {
		if !runID.MatchString(entry.Name()) {
			continue
		}
		if r := e.run(entry.Name()); exists(r.path("request.json")) {
			s, err := r.status()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.id, err)
			}
			list = append(list, s)
		}
	}
	slices.SortFunc(list, func(a, b *Status) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return list, nil
}

// Wait returns the status of a run as soon as nothing works on it.
func (e *Engine) Wait(id string) (*Status, error) {
	for {
		s, err := e.Status(id)
		if err != nil || s.State != Running {
			return s, err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// LogPath returns the file with the output of the newest attempt, or of the
// repository's check.
func (e *Engine) LogPath(id string, check bool) (string, error) {
	r, err := e.find(id)
	if err != nil {
		return "", err
	}
	if check {
		return filepath.Join(r.handoff(), "check.log"), nil
	}
	a, err := r.attempt()
	if err != nil {
		return "", err
	}
	return r.attemptPath(a.Number, "log"), nil
}

// Cancel stops the work on a run. Resume can continue it.
func (e *Engine) Cancel(id string) (*Status, error) {
	r, err := e.find(id)
	if err != nil {
		return nil, err
	}
	s, err := r.status()
	if err != nil {
		return nil, err
	}
	if s.State != Running {
		return nil, refuse("not-running", "run %s is not running: it has the outcome %s", id, s.Outcome)
	}
	if err := r.cancel(s.Attempt); err != nil {
		return nil, err
	}
	return r.status()
}

// Resume continues a run without new instructions: a stopped attempt from the
// step where it stopped, a broken base from the start, and a problem with
// publishing or with GitHub's checks from the publish step. With publish, it
// also publishes a finished dry run.
func (e *Engine) Resume(id string, publish bool) (*Status, error) {
	r, err := e.find(id)
	if err != nil {
		return nil, err
	}
	return r.next(func(s *Status, a Attempt) (*Attempt, error) {
		info := outcomes[s.Outcome]
		switch {
		case s.Outcome == Verified && !publish:
			return nil, refuse("not-allowed", "run %s is a finished dry run; resume it with publish to open the pull request", id)
		case s.Outcome == Verified:
			return &Attempt{Entry: entryPublish, Publish: true}, nil
		case info.resume == "":
			return nil, refuse("not-allowed", "run %s cannot be resumed from the outcome %s; allowed: %s", id, s.Outcome, allowed(s.Next))
		case info.resume == sameAttempt:
			if publish && !a.Publish {
				return nil, refuse("not-allowed", "run %s must finish its dry run before it can be published", id)
			}
			return nil, nil
		}
		return &Attempt{Entry: info.resume, Publish: a.Publish || publish}, nil
	})
}

// Revise gives new instructions for a run that has produced or tried a change.
// The work goes onto the newest base, and then through every gate again.
// Feedback may be empty if the outcome itself says what is wrong.
func (e *Engine) Revise(id, feedback string, fromPR bool) (*Status, error) {
	r, err := e.find(id)
	if err != nil {
		return nil, err
	}
	return r.next(func(s *Status, a Attempt) (*Attempt, error) {
		info := outcomes[s.Outcome]
		if !info.revise {
			return nil, refuse("not-allowed", "run %s cannot be revised from the outcome %s; allowed: %s", id, s.Outcome, allowed(s.Next))
		}
		text := strings.TrimSpace(feedback)
		if fromPR {
			comments, err := r.pullRequestFeedback()
			if err != nil {
				return nil, err
			}
			text = strings.TrimSpace(text + "\n\n" + comments)
		}
		if text == "" && !info.explains {
			return nil, refuse("feedback-required", "the outcome %s of run %s does not say what to change, so feedback is required", s.Outcome, id)
		}
		if info.explains {
			text = strings.TrimSpace(fmt.Sprintf("The last attempt ended with `%s`:\n\n%s\n\n%s", s.Outcome, s.Reason, text))
		}
		if s.Outcome == CIFailed {
			if log, err := os.ReadFile(filepath.Join(r.handoff(), "ci-failure.log")); err == nil {
				text += "\n\nThe end of the failed jobs' logs:\n" + string(log)
			}
		}
		return &Attempt{Entry: entryFix, Publish: a.Publish, Feedback: text}, nil
	})
}

func allowed(next []string) string {
	if len(next) == 0 {
		return "nothing, a person must look"
	}
	return strings.Join(next, ", ")
}

func (e *Engine) run(id string) run { return run{engine: e, id: id, dir: filepath.Join(e.Runs, id)} }

var runID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*-[0-9a-f]{10}$`)

func (e *Engine) find(id string) (run, error) {
	r := e.run(id)
	if !runID.MatchString(id) || !exists(r.path("request.json")) {
		return run{}, refuse("not-found", "no run %q", id)
	}
	return r, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeJSON replaces a file in one step, so that a reader never sees half of it.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
