package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	goflag "flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests run the real runbook, scripts and acp-runner. Only the two agents
// and `gh` are fakes (testdata/), and the remote is a local bare repository.

func TestMain(m *testing.M) {
	// The engine starts this test binary as its supervisor.
	if len(os.Args) == 3 && os.Args[1] == "_supervise" {
		e := &Engine{Pipeline: os.Getenv("TEST_PIPELINE"), Runs: os.Getenv("TEST_RUNS")}
		if err := e.Supervise(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	code := m.Run()
	if built.dir != "" {
		_ = os.RemoveAll(built.dir)
	}
	os.Exit(code)
}

type world struct {
	t      *testing.T
	engine *Engine
	remote string // bare repository
	seed   string // checkout to move the base branch with
	github string // state of the fake GitHub
	repo   string // what to pass as Request.Repo
}

const okCheck = "ci:\n\t%s\n\t@test ! -f ok || grep -q good ok || { echo \"ok must say good\"; exit 1; }\n"

// newWorld sets up a repository whose check passes without a file `ok`, and
// needs the word "good" when `ok` exists.
func newWorld(t *testing.T, scenario string) *world {
	t.Helper()
	dir := t.TempDir()
	source, err := filepath.Abs("../../pipeline")
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(source, "node_modules")) {
		t.Fatal("pipeline/node_modules is missing: run make setup")
	}
	testdata, _ := filepath.Abs("testdata")
	w := &world{
		t: t, remote: filepath.Join(dir, "acme", "widget.git"), seed: filepath.Join(dir, "seed"),
		github: filepath.Join(dir, "github"),
	}
	w.repo = w.remote
	pipeline, bin := filepath.Join(dir, "pipeline"), filepath.Join(dir, "bin")
	for _, d := range []string{pipeline, bin, w.github} {
		must(t, os.MkdirAll(d, 0o755))
	}

	// The same pipeline, with the two adapters replaced.
	for _, name := range []string{"scripts", "prompts", "node_modules"} {
		must(t, os.Symlink(filepath.Join(source, name), filepath.Join(pipeline, name)))
	}
	adapters := regexp.MustCompile(`node_modules/\.bin/(claude-agent|codex)-acp`)
	for _, name := range []string{"deliver.yaml", "triage.yaml", "discover.yaml"} {
		data, err := os.ReadFile(filepath.Join(source, name))
		must(t, err)
		must(t, os.WriteFile(filepath.Join(pipeline, name), adapters.ReplaceAll(data, []byte(testdata+"/fake-agent.mjs")), 0o644))
	}
	must(t, os.Symlink(testdata+"/fake-gh.mjs", filepath.Join(bin, "gh")))
	// Without a fake mise, the real one would put the real gh back on PATH.
	must(t, os.WriteFile(filepath.Join(bin, "mise"), []byte("#!/bin/sh\n"), 0o755))

	// A git configuration of its own, where github.com/acme is the local remote.
	config := filepath.Join(dir, "gitconfig")
	must(t, os.WriteFile(config, fmt.Appendf(nil,
		"[user]\nname = Test\nemail = test@example.com\n[init]\ndefaultBranch = main\n[url %q]\ninsteadOf = https://github.com/acme/\n",
		filepath.Dir(w.remote)+"/"), 0o644))
	for name, value := range map[string]string{
		"PATH": bin + ":" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL": config, "GIT_CONFIG_SYSTEM": "/dev/null",
		"TEST_PIPELINE": pipeline, "TEST_RUNS": filepath.Join(dir, "runs"),
		"FAKE_SCENARIO": scenario, "GH_SCENARIO": scenario, "GH_STATE": w.github, "GH_REMOTE": w.remote,
		"POLL_SECONDS": "0", "SETTLE_SECONDS": "0",
	} {
		t.Setenv(name, value)
	}

	w.sh(dir, "git init -q "+w.seed)
	w.commit("Makefile", fmt.Sprintf(okCheck, "@true"))
	w.sh(dir, "git clone -q --bare "+w.seed+" "+w.remote+" && git -C "+w.remote+" remote remove origin")
	w.sh(w.seed, "git remote add origin "+w.remote)

	self, err := os.Executable()
	must(t, err)
	w.engine = &Engine{Pipeline: pipeline, Runs: filepath.Join(dir, "runs"), Supervisor: []string{self, "_supervise"}}
	// Nothing may still write to the folder when the test removes it.
	t.Cleanup(func() {
		list, _ := w.engine.List()
		for _, s := range list {
			if s.State == Running {
				_, _ = w.engine.Cancel(s.ID)
			}
		}
	})
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (w *world) sh(dir, command string) string {
	w.t.Helper()
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit changes a file on the base branch in the seed checkout.
func (w *world) commit(file, content string) {
	w.t.Helper()
	must(w.t, os.WriteFile(filepath.Join(w.seed, file), []byte(content), 0o644))
	w.sh(w.seed, "git add -A && git commit -q -m seed")
}

// pushBase also moves the base branch of the remote.
func (w *world) pushBase(file, content string) {
	w.t.Helper()
	w.commit(file, content)
	w.sh(w.seed, "git push -q origin main")
}

func (w *world) onGitHub() *world { w.repo = "acme/widget"; return w }

func (w *world) request() Request {
	return Request{
		Repo: w.repo, Publish: true, CheckTimeout: "1m", CITimeout: "1m", ReadyLabel: "ready-for-human",
		Spec: Spec{Title: "feat: add ok", Description: "add ok", Acceptance: []string{"ok exists"}},
	}
}

// deliver starts a run and waits for its end.
func (w *world) deliver(change ...func(*Request)) *Status {
	w.t.Helper()
	req := w.request()
	for _, f := range change {
		f(&req)
	}
	s, created, err := w.engine.Start(req)
	must(w.t, err)
	if !created || s.State != Running {
		w.t.Fatalf("created = %v, state = %s; want a new, running run", created, s.State)
	}
	return w.wait(s.ID)
}

func (w *world) wait(id string) *Status {
	w.t.Helper()
	s, err := w.engine.Wait(id)
	must(w.t, err)
	return s
}

func (w *world) resume(id string, publish bool) *Status {
	w.t.Helper()
	_, err := w.engine.Resume(id, publish)
	must(w.t, err)
	return w.wait(id)
}

func (w *world) revise(id, feedback string, fromPR bool) *Status {
	w.t.Helper()
	_, err := w.engine.Revise(id, feedback, fromPR)
	must(w.t, err)
	return w.wait(id)
}

func (w *world) want(s *Status, outcome string) {
	w.t.Helper()
	if s.Outcome != outcome {
		log, _ := w.engine.LogPath(s.ID, false)
		data, _ := os.ReadFile(log)
		w.t.Fatalf("outcome = %s (%s), want %s\n%s", s.Outcome, s.Reason, outcome, data)
	}
}

// file reads a file of the run, and returns "" if there is none.
func (w *world) file(s *Status, name string) string {
	data, _ := os.ReadFile(filepath.Join(s.Dir, name))
	return strings.TrimSpace(string(data))
}

func (w *world) wantRoles(s *Status, want string) {
	w.t.Helper()
	if got := strings.Join(strings.Fields(w.file(s, "handoff/roles")), " "); got != want {
		w.t.Errorf("agents ran as %q, want %q", got, want)
	}
}

// branch returns the commit of the delivery branch on the remote, or "".
func (w *world) branch() string {
	return w.sh(w.remote, "git for-each-ref --format='%(objectname)' refs/heads/acp/")
}

func (w *world) wantPushed(s *Status, content string) {
	w.t.Helper()
	head := w.branch()
	if head == "" || head != s.Head {
		w.t.Fatalf("remote has %q, but %q passed both gates", head, s.Head)
	}
	if got := w.sh(w.remote, "git show "+head+":ok"); got != content {
		w.t.Errorf("pushed ok = %q, want %q", got, content)
	}
}

func (w *world) wantNothingPushed() {
	w.t.Helper()
	if head := w.branch(); head != "" {
		w.t.Errorf("the remote has the branch at %s, want none", head)
	}
}

func (w *world) wantGitHub(want string) {
	w.t.Helper()
	data, _ := os.ReadFile(filepath.Join(w.github, "log"))
	if got := strings.Join(strings.Split(strings.TrimSpace(string(data)), "\n"), ", "); got != want {
		w.t.Errorf("changes to the pull request: %s\nwant: %s", got, want)
	}
}

func (w *world) wantReason(s *Status, part string) {
	w.t.Helper()
	if !strings.Contains(s.Reason, part) {
		w.t.Errorf("reason = %q, want it to contain %q", s.Reason, part)
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var known *Error
	if !errors.As(err, &known) || known.Code != code {
		t.Errorf("error = %v, want the code %s", err, code)
	}
}

// --- The gates ---

func TestGates(t *testing.T) {
	for _, test := range []struct {
		scenario, outcome, roles string
		pushed, reason           string
	}{
		{scenario: "happy", outcome: Pushed, roles: "code review", pushed: "good"},
		{scenario: "red-then-green", outcome: Pushed, roles: "code fix review", pushed: "good\nfixed"},
		{scenario: "never-green", outcome: CheckFailed, roles: "code fix fix fix", reason: "ok must say good"},
		{scenario: "block-once", outcome: Pushed, roles: "code review fix review", pushed: "good\nfixed"},
		{scenario: "always-block", outcome: ReviewBlocked, roles: "code review fix review fix review", reason: "wrong content"},
		{scenario: "edit-makefile", outcome: CheckFailed, roles: "code fix fix fix", reason: "Makefile"},
		{scenario: "reviewer-edits", outcome: Pushed, roles: "code review", pushed: "good"},
		{scenario: "question", outcome: NeedsInfo, roles: "code", reason: "Which ok?"},
	} {
		t.Run(test.scenario, func(t *testing.T) {
			w := newWorld(t, test.scenario)
			s := w.deliver()
			w.want(s, test.outcome)
			w.wantRoles(s, test.roles)
			w.wantReason(s, test.reason)
			if test.pushed != "" {
				w.wantPushed(s, test.pushed)
			} else {
				w.wantNothingPushed()
			}
		})
	}
}

func TestAgentHasNoCredentials(t *testing.T) {
	w := newWorld(t, "push-directly")
	if got := w.file(w.deliver(), "handoff/direct-push"); got != "failed" {
		t.Errorf("a push by the agent %s, want failed", got)
	}
}

func TestBrokenBase(t *testing.T) {
	w := newWorld(t, "happy")
	w.pushBase("Makefile", "ci:\n\t@echo broken; false\n")
	s := w.deliver()
	w.want(s, BaseBroken)
	w.wantReason(s, "broken")
	w.wantRoles(s, "")

	w.pushBase("Makefile", fmt.Sprintf(okCheck, "@true"))
	s = w.resume(s.ID, false)
	w.want(s, Pushed)
	w.wantPushed(s, "good")
}

// --- Starting ---

func TestSameKeySameRun(t *testing.T) {
	w := newWorld(t, "happy")
	var created sync.Map
	var group sync.WaitGroup
	for i := range 8 {
		group.Go(func() {
			s, isNew, err := w.engine.Start(w.request())
			if err != nil {
				t.Error(err)
				return
			}
			created.Store(i, fmt.Sprint(s.ID, isNew))
		})
	}
	group.Wait()
	ids := map[string]int{}
	created.Range(func(_, value any) bool { ids[value.(string)]++; return true })
	list, err := w.engine.List()
	must(t, err)
	if len(list) != 1 || ids[list[0].ID+"true"] != 1 || ids[list[0].ID+"false"] != 7 {
		t.Fatalf("8 equal requests gave %v", ids)
	}
	s := w.wait(list[0].ID)
	w.want(s, Pushed)
	w.wantRoles(s, "code review")
}

func TestKeys(t *testing.T) {
	w := newWorld(t, "happy")
	first := w.deliver(func(r *Request) { r.Key = "ticket-1" })
	other := w.request()
	other.Key, other.Spec.Title = "ticket-1", "feat: something else"
	_, _, err := w.engine.Start(other)
	wantCode(t, err, "key-conflict")
	other.Key = "ticket-2"
	second, created, err := w.engine.Start(other)
	must(t, err)
	if !created || second.ID == first.ID {
		t.Errorf("a new key gave run %s, created = %v", second.ID, created)
	}
	w.wait(second.ID)
}

func TestInvalidRequests(t *testing.T) {
	w := newWorld(t, "happy")
	for code, change := range map[string]func(*Request){
		"invalid-spec":    func(r *Request) { r.Spec.Acceptance = nil },
		"invalid-request": func(r *Request) { r.CITimeout = "soon" },
	} {
		req := w.request()
		change(&req)
		_, _, err := w.engine.Start(req)
		wantCode(t, err, code)
	}
	_, err := w.engine.Status("../../etc-0123456789")
	wantCode(t, err, "not-found")
}

func TestCanonicalRepo(t *testing.T) {
	for _, repo := range []string{
		"acme/widget", "git@github.com:acme/widget.git", "ssh://git@github.com/acme/widget",
		"https://github.com/acme/widget", "https://github.com/acme/widget.git",
	} {
		if got, err := canonicalRepo(repo); err != nil || got != "https://github.com/acme/widget.git" {
			t.Errorf("canonicalRepo(%q) = %q, %v", repo, got, err)
		}
	}
}

// --- Stopping and continuing ---

// waitFor waits until a condition holds. The limit only ends a broken test.
func (w *world) waitFor(what string, condition func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(time.Minute); !condition(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatalf("no %s after a minute", what)
		}
	}
}

// startHeld starts a run whose check does not end before release is called, and
// waits until that check works.
func (w *world) startHeld() (s *Status, release func()) {
	w.t.Helper()
	hold, started := filepath.Join(w.github, "hold"), filepath.Join(w.github, "started")
	must(w.t, os.WriteFile(hold, nil, 0o644))
	w.pushBase("Makefile", fmt.Sprintf(okCheck, fmt.Sprintf("@touch %s; while [ -e %s ]; do sleep 0.1; done", started, hold)))
	req := w.request()
	req.SkipBaseline = true
	s, _, err := w.engine.Start(req)
	must(w.t, err)
	w.waitFor("check", func() bool { return exists(started) })
	s, err = w.engine.Status(s.ID)
	must(w.t, err)
	if s.State != Running || s.Step != "verify" {
		w.t.Fatalf("state = %s, step = %s; want a running verify", s.State, s.Step)
	}
	return s, func() { must(w.t, os.Remove(hold)) }
}

// processes lists the processes that belong to the runs of this test.
func (w *world) processes() string {
	out, _ := exec.Command("pgrep", "-f", "--", w.engine.Runs).Output()
	return string(out)
}

func TestCancelAndResume(t *testing.T) {
	w := newWorld(t, "happy")
	s, release := w.startHeld()
	_, err := w.engine.Revise(s.ID, "more", false)
	wantCode(t, err, "busy")

	s, err = w.engine.Cancel(s.ID)
	must(t, err)
	w.want(s, Cancelled)
	w.wantNothingPushed()
	if alive := w.processes(); alive != "" {
		t.Errorf("processes of the run are still alive: %s", alive)
	}
	release()
	_, err = w.engine.Cancel(s.ID)
	wantCode(t, err, "not-running")

	s = w.resume(s.ID, false)
	w.want(s, Pushed)
	w.wantRoles(s, "code review") // the finished code step did not run again
}

func TestSupervisorKilled(t *testing.T) {
	w := newWorld(t, "happy")
	s, release := w.startHeld()
	pid, err := strconv.Atoi(w.file(s, "pid"))
	must(t, err)
	must(t, syscall.Kill(pid, syscall.SIGKILL))
	s = w.wait(s.ID)
	w.want(s, Interrupted)
	w.waitFor("end of acp-runner, which must not outlive its supervisor", func() bool { return w.processes() == "" })
	release()
	s = w.resume(s.ID, false)
	w.want(s, Pushed)
	w.wantRoles(s, "code review")
}

func TestDryRunThenPublish(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver(func(r *Request) { r.Publish = false })
	w.want(s, Verified)
	w.wantNothingPushed()
	if got := strings.Join(s.Next, ","); got != "resume --publish,revise" {
		t.Errorf("next = %s", got)
	}
	_, err := w.engine.Resume(s.ID, false)
	wantCode(t, err, "not-allowed")

	s = w.resume(s.ID, true)
	w.want(s, Pushed)
	w.wantPushed(s, "good")
	w.wantRoles(s, "code review") // no agent ran again
}

// --- GitHub ---

func TestGitHub(t *testing.T) {
	for _, test := range []struct{ scenario, outcome, changes, reason string }{
		{"green", ReadyForHuman, "create, ready, label ready-for-human", ""},
		{"optional-red", ReadyForHuman, "create, ready, label ready-for-human", ""},
		{"never-starts", CITimeout, "create", "still waiting for: Lint"},
		{"conflict", Conflict, "create", "conflicts with main"},
		{"no-checks", CITimeout, "create", "started no checks"},
		{"head-moves", PRMoved, "create, ready", "not the reviewed commit"},
		{"revoked", ReadyFailed, "create, ready, label ready-for-human", "something removed the label"},
	} {
		t.Run(test.scenario, func(t *testing.T) {
			w := newWorld(t, test.scenario).onGitHub()
			s := w.deliver(func(r *Request) {
				if test.scenario == "never-starts" {
					t.Setenv("POLL_SECONDS", "1")
					r.CITimeout = "8s"
				}
			})
			w.want(s, test.outcome)
			w.wantGitHub(test.changes)
			w.wantReason(s, test.reason)
			if s.PR != "https://github.com/acme/widget/pull/7" {
				t.Errorf("pr = %q", s.PR)
			}
		})
	}
}

func TestReadyLabel(t *testing.T) {
	for label, changes := range map[string]string{"needs eyes": "create, ready, label needs eyes", "": "create, ready"} {
		w := newWorld(t, "green").onGitHub()
		w.want(w.deliver(func(r *Request) { r.ReadyLabel = label }), ReadyForHuman)
		w.wantGitHub(changes)
	}
}

func TestMissingLabel(t *testing.T) {
	w := newWorld(t, "no-label").onGitHub()
	s := w.deliver()
	w.want(s, SetupFailed)
	w.wantReason(s, `cannot find the label "ready-for-human"`)
	w.wantRoles(s, "") // found before any agent ran
	must(t, os.WriteFile(filepath.Join(w.github, "label-exists"), nil, 0o644))
	w.want(w.resume(s.ID, false), ReadyForHuman)
}

func TestFlakyCheckResume(t *testing.T) {
	w := newWorld(t, "ci-flaky").onGitHub()
	s := w.deliver()
	w.want(s, CIFailed)
	must(t, os.WriteFile(filepath.Join(w.github, "rerun"), nil, 0o644))
	s = w.resume(s.ID, false)
	w.want(s, ReadyForHuman)
	w.wantGitHub("create, update, ready, label ready-for-human")
	w.wantRoles(s, "code review")
}

// --- Revising ---

func TestReviseAfterFailedCI(t *testing.T) {
	w := newWorld(t, "ci-red").onGitHub()
	s := w.deliver()
	w.want(s, CIFailed)
	w.wantGitHub("create")

	s = w.revise(s.ID, "", false) // the outcome says enough
	w.want(s, ReadyForHuman)
	w.wantRoles(s, "code review fix review")
	w.wantPushed(s, "good\nfixed")
	w.wantGitHub("create, update, ready, label ready-for-human")
	if prompt := w.file(s, "handoff/fix-prompt.txt"); !strings.Contains(prompt, "lint says: ok is not fixed") {
		t.Errorf("the fixer did not get the log of the failed job:\n%s", prompt)
	}
}

func TestReviseAfterHumanReview(t *testing.T) {
	w := newWorld(t, "green").onGitHub()
	s := w.deliver()
	w.want(s, ReadyForHuman)
	_, err := w.engine.Revise(s.ID, " ", false)
	wantCode(t, err, "feedback-required")

	s = w.revise(s.ID, "use a better word", true)
	w.want(s, ReadyForHuman)
	w.wantPushed(s, "good\nfixed")
	// The old commit's label goes away before the new commit arrives.
	w.wantGitHub("create, ready, label ready-for-human, unlabel, draft, update, ready, label ready-for-human")
	prompt := w.file(s, "handoff/fix-prompt.txt")
	for _, part := range []string{"use a better word", "### owner on ok:3", "rename this"} {
		if !strings.Contains(prompt, part) {
			t.Errorf("the fixer did not get %q", part)
		}
	}
	if strings.Contains(prompt, "evil") {
		t.Error("the fixer got a comment from a stranger")
	}
}

func TestReviseAnswersQuestion(t *testing.T) {
	w := newWorld(t, "question")
	s := w.deliver()
	w.want(s, NeedsInfo)
	s = w.revise(s.ID, "the good one", false)
	w.want(s, Pushed)
	w.wantPushed(s, "good\nfixed")
}

func TestReviseMovesToNewBase(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver()
	w.pushBase("other", "new on main\n")
	s = w.revise(s.ID, "more", false)
	w.want(s, Pushed)
	if got := w.sh(w.remote, "git show "+s.Head+":other"); got != "new on main" {
		t.Errorf("other = %q", got)
	}
	if n := w.sh(w.remote, "git rev-list --count main.."+s.Head); n != "1" {
		t.Errorf("the branch is %s commits ahead of main, want 1", n)
	}
}

func TestReviseWithConflict(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver()
	w.pushBase("ok", "good from main\n")
	s = w.revise(s.ID, "more", false)
	w.want(s, Pushed)
	w.wantPushed(s, "good\nfixed")
	if prompt := w.file(s, "handoff/fix-prompt.txt"); !strings.Contains(prompt, "Resolve the conflict markers in:\nok") {
		t.Errorf("the fixer did not learn about the conflict:\n%s", prompt)
	}
}

func TestLeavesOthersWorkAlone(t *testing.T) {
	t.Run("remote", func(t *testing.T) {
		w := newWorld(t, "happy")
		s := w.deliver()
		w.sh(w.seed, "git fetch -q origin "+s.Head+" && git checkout -q FETCH_HEAD && git commit -q --allow-empty -m theirs && git push -q origin HEAD:refs/heads/acp/"+s.ID)
		theirs := w.branch()
		s = w.revise(s.ID, "more", false)
		w.want(s, PRMoved)
		if w.branch() != theirs {
			t.Error("the run overwrote somebody else's commit")
		}
	})
	t.Run("github", func(t *testing.T) {
		w := newWorld(t, "green").onGitHub()
		s := w.deliver()
		w.sh(w.seed, "git fetch -q origin "+s.Head+" && git checkout -q FETCH_HEAD && git commit -q --allow-empty -m theirs && git push -q origin HEAD:refs/heads/acp/"+s.ID)
		s = w.revise(s.ID, "more", false)
		w.want(s, PRMoved)
		w.wantRoles(s, "code review") // found before any agent ran
	})
	t.Run("merged", func(t *testing.T) {
		w := newWorld(t, "green").onGitHub()
		s := w.deliver()
		must(t, os.WriteFile(filepath.Join(w.github, "merged"), nil, 0o644))
		s = w.revise(s.ID, "more", false)
		w.want(s, PRClosed)
		if len(s.Next) != 0 {
			t.Errorf("next = %v, want nothing", s.Next)
		}
	})
}

// --- Triage ---

func TestTriage(t *testing.T) {
	for scenario, decision := range map[string]string{"happy": "ready", "reject": "reject"} {
		w := newWorld(t, scenario)
		result, err := w.engine.Triage(t.Context(), t.Output(), w.repo, "", "add ok", 0)
		must(t, err)
		if result.Decision != decision || (result.Spec != nil) != (decision == "ready") {
			t.Errorf("%s: triage = %+v", scenario, result)
		}
		if result.Spec != nil {
			must(t, result.Spec.validate())
		}
		if left, _ := os.ReadDir(w.engine.Runs); len(left) != 0 {
			t.Errorf("triage left %v behind", left)
		}
	}
}

// --- The command line, as a caller sees it ---

// TestCLITranscripts runs the built `deliver` command through whole stories,
// with the real runbook, scripts and acp-runner, and compares what a caller
// sees with testdata/transcripts/: the output and exit status of each command,
// the progress in the log, the steps, and what reached git and the fake GitHub.
// The transcripts were written with -update before the engine had a runner
// interface, so they pin the behavior of the unchanged engine.
func TestCLITranscripts(t *testing.T) {
	cli := deliverCommand(t)
	for _, test := range []struct {
		name, scenario string
		github         bool
		play           func(*session)
	}{
		{"success", "happy", false, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.deliver(c.spec(), c.startArgs()...) // the same request finds the same run
			c.deliver("", "status", "nothing-0123456789")
			c.deliver("", "list")
			c.logs(id)
		}},
		{"success-github", "green", true, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"broken-baseline", "happy", false, func(c *session) {
			c.w.pushBase("Makefile", "ci:\n\t@echo broken; false\n")
			id := c.start()
			c.deliver("", "wait", id)
			c.logs(id)
			c.w.pushBase("Makefile", fmt.Sprintf(okCheck, "@true"))
			c.deliver("", "resume", id)
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"exhausted-repairs", "never-green", false, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"review-blocked", "always-block", false, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"invalid-review", "invalid-review", false, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"question", "question", false, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.deliver("", "resume", id)
			c.deliver("the good one\n", "revise", id, "--feedback", "-")
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"cancel", "happy", false, func(c *session) {
			id, release := c.startHeld()
			c.deliver("", "status", id)
			c.deliver("more\n", "revise", id, "--feedback", "-")
			c.deliver("", "cancel", id)
			c.deliver("", "cancel", id)
			release()
			c.logs(id)
			c.deliver("", "resume", id)
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"interrupt", "happy", false, func(c *session) {
			id, release := c.startHeld()
			pid, err := strconv.Atoi(c.w.file(&Status{Dir: filepath.Join(c.w.engine.Runs, id)}, "pid"))
			must(c.w.t, err)
			must(c.w.t, syscall.Kill(pid, syscall.SIGKILL))
			c.deliver("", "wait", id)
			c.w.waitFor("end of acp-runner", func() bool { return c.w.processes() == "" })
			release()
			c.deliver("", "resume", id)
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"publish-only-resume", "happy", false, func(c *session) {
			id := c.start("--publish=false")
			c.deliver("", "wait", id)
			c.effects("after the dry run")
			c.deliver("", "resume", id)
			c.deliver("", "resume", id, "--publish")
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"publish-only-resume-github", "green", true, func(c *session) {
			id := c.start("--publish=false")
			head, _ := c.deliver("", "wait", id)["head"].(string)
			if head == "" {
				c.w.t.Fatalf("the dry run verified no commit:\n%s", c.text.String())
			}
			c.effects("after the dry run")
			c.wantPublished("")
			c.deliver("", "resume", id)
			c.wantPublished("")
			c.deliver("", "resume", id, "--publish")
			c.deliver("", "wait", id)
			c.logs(id)
			c.wantPublished(head)
		}},
		{"ci-resume", "ci-flaky", true, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.effects("after the failed checks")
			must(c.w.t, os.WriteFile(filepath.Join(c.w.github, "rerun"), nil, 0o644))
			c.deliver("", "resume", id)
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"revise", "green", true, func(c *session) {
			id := c.start()
			c.deliver("", "wait", id)
			c.effects("after the first delivery")
			c.deliver(" \n", "revise", id, "--feedback", "-")
			c.deliver("use a better word\n", "revise", id, "--feedback", "-", "--from-pr")
			c.deliver("", "wait", id)
			c.logs(id)
		}},
		{"triage", "happy", false, func(c *session) {
			c.deliver("add ok\n", "triage", "--repo", c.w.repo, "--request", "-")
		}},
		{"triage-reject", "reject", false, func(c *session) {
			c.deliver("add ok\n", "triage", "--repo", c.w.repo, "--request", "-")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t, test.scenario)
			if test.github {
				w.onGitHub()
			}
			c := newSession(w, cli)
			test.play(c)
			c.effects("at the end")
			c.compare(filepath.Join("testdata", "transcripts", test.name+".txt"))
		})
	}
}

var update = goflag.Bool("update", false, "write the expected transcripts of TestCLITranscripts again")

var built struct {
	sync.Once
	dir, path string
	err       error
}

// deliverCommand builds cmd/deliver once for all tests.
func deliverCommand(t *testing.T) string {
	t.Helper()
	built.Do(func() {
		if built.dir, built.err = os.MkdirTemp("", "deliver-cli-"); built.err != nil {
			return
		}
		built.path = filepath.Join(built.dir, "deliver")
		out, err := exec.Command("go", "build", "-buildvcs=false", "-o", built.path, "../../cmd/deliver").CombinedOutput()
		if err != nil {
			built.err = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	must(t, built.err)
	return built.path
}

// session is one story told with the command line. It writes down what a
// caller sees, with the values that change from one test run to the next
// replaced by names.
type session struct {
	w     *world
	cli   string
	text  strings.Builder
	words []string // replacements of literal text, in order
}

func newSession(w *world, cli string) *session {
	c := &session{w: w, cli: cli}
	// The remote logs every push, also of the base branch.
	hook := filepath.Join(w.remote, "hooks", "post-receive")
	must(w.t, os.WriteFile(hook, fmt.Appendf(nil, "#!/bin/sh\ncat >>%q\n", filepath.Join(w.github, "pushes")), 0o755))
	root := filepath.Dir(w.github)
	source, _ := filepath.Abs("../..")
	c.words = []string{root, "<tmp>", source, "<src>"}
	if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
		c.words = append(c.words, real, "<tmp>")
	}
	return c
}

func (c *session) spec() string {
	data, err := json.Marshal(c.w.request().Spec)
	must(c.w.t, err)
	return string(data)
}

func (c *session) startArgs(extra ...string) []string {
	args := []string{"start", "--repo", c.w.repo, "--spec", "-", "--publish", "--check-timeout", "1m", "--ci-timeout", "1m"}
	return append(args, extra...)
}

// start starts a run and returns its ID. The run's ID and key come from the
// path of the local remote, so they get names.
func (c *session) start(extra ...string) string {
	c.w.t.Helper()
	out := c.deliver(c.spec(), c.startArgs(extra...)...)
	id, _ := out["id"].(string)
	if id == "" {
		c.w.t.Fatalf("start gave no run:\n%s", c.text.String())
	}
	if c.w.repo == c.w.remote {
		key, _ := out["key"].(string)
		c.words = append(c.words, id, "<run>", key, "<key>")
	}
	return id
}

// startHeld starts a run whose check waits until release is called, and waits
// until that check works.
func (c *session) startHeld() (id string, release func()) {
	w := c.w
	w.t.Helper()
	hold, started := filepath.Join(w.github, "hold"), filepath.Join(w.github, "started")
	must(w.t, os.WriteFile(hold, nil, 0o644))
	w.pushBase("Makefile", fmt.Sprintf(okCheck, "@touch "+started+"; while [ -e "+hold+" ]; do sleep 0.1; done"))
	id = c.start("--skip-baseline")
	w.waitFor("check", func() bool { return exists(started) })
	return id, func() { must(w.t, os.Remove(hold)) }
}

// deliver runs the command line, writes down the command, its exit status and
// its output, and returns standard output as JSON if it is JSON.
func (c *session) deliver(stdin string, args ...string) map[string]any {
	c.w.t.Helper()
	cmd := exec.Command(c.cli, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = c.w.cliEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		c.w.t.Fatal(err)
	}
	fmt.Fprintf(&c.text, "$ deliver %s\nexit %d\n", strings.Join(args, " "), cmd.ProcessState.ExitCode())
	var out map[string]any
	_ = json.Unmarshal(stdout.Bytes(), &out)
	text := stdout.String()
	// start, resume and revise return while the supervisor begins: how far it
	// got is a race, so the step and the steps of a running run get no value.
	if out != nil && out["state"] == Running && (args[0] == "start" || args[0] == "resume" || args[0] == "revise") {
		text = racing.ReplaceAllString(text, `$1"<racing>"`)
	}
	c.text.WriteString(text)
	if args[0] == "triage" {
		c.progress("stderr", stderr.String())
	} else if stderr.Len() > 0 {
		c.text.WriteString("stderr: " + stderr.String())
	}
	return out
}

// cliEnv is the environment of the command line: this world's pipeline and
// runs, the default label, and no variables of a make that runs the tests,
// which would change the output of the repository's check.
func (w *world) cliEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return name == "READY_LABEL" || strings.HasPrefix(name, "DELIVER_") ||
			slices.Contains([]string{"MAKELEVEL", "MAKEFLAGS", "MFLAGS", "MAKEOVERRIDES", "MAKE_TERMOUT", "MAKE_TERMERR"}, name)
	}), "DELIVER_PIPELINE="+w.engine.Pipeline, "DELIVER_RUNS="+w.engine.Runs)
}

var racing = regexp.MustCompile(`(?s)("step": |"steps": )("[^"]*"|\[\]|\[.*?\n  \])`)

// logs writes down the progress of the newest attempt: the runner's own lines
// and the supervisor's last line.
func (c *session) logs(id string) {
	c.w.t.Helper()
	cmd := exec.Command(c.cli, "logs", id)
	cmd.Env = c.w.cliEnv()
	out, err := cmd.Output()
	must(c.w.t, err)
	fmt.Fprintf(&c.text, "$ deliver logs %s\nexit 0\n", id)
	c.progress("log", string(out))
}

func (c *session) progress(name, text string) {
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "[runner] ") || strings.HasPrefix(line, "deliver: ") {
			c.text.WriteString(name + ": " + line)
		}
	}
}

// effects writes down what reached the remote and the fake GitHub, and which
// agents ran.
func (c *session) effects(when string) {
	w := c.w
	w.t.Helper()
	fmt.Fprintf(&c.text, "== effects %s\n", when)
	if runs, _ := os.ReadDir(w.engine.Runs); len(runs) > 0 {
		for _, run := range runs {
			if roles := filepath.Join(w.engine.Runs, run.Name(), "handoff", "roles"); exists(roles) || runID.MatchString(run.Name()) {
				data, _ := os.ReadFile(roles)
				fmt.Fprintf(&c.text, "agents: %s\n", strings.Join(strings.Fields(string(data)), " "))
			}
		}
	}
	data, _ := os.ReadFile(filepath.Join(w.github, "pushes"))
	c.text.WriteString("pushes:\n" + indent(string(data)))
	c.text.WriteString("refs:\n" + indent(w.sh(w.remote, "git for-each-ref --format='%(objectname) %(refname)'")))
	c.text.WriteString("commits:\n" + indent(w.sh(w.remote, "git log --all --topo-order --format='%H %P %s'")))
	for _, ref := range strings.Fields(w.sh(w.remote, "git for-each-ref --format='%(refname)' refs/heads/acp/")) {
		fmt.Fprintf(&c.text, "%s:ok = %q\n", ref, w.sh(w.remote, "git show "+ref+":ok"))
	}
	data, _ = os.ReadFile(filepath.Join(w.github, "log"))
	c.text.WriteString("github:\n" + indent(string(data)))
}

// wantPublished checks what reached the remote and the fake GitHub. With no
// head, nothing did. With a head, the remote received exactly one push, of the
// delivery branch at head, and the fake GitHub created exactly one pull
// request.
func (c *session) wantPublished(head string) {
	t := c.w.t
	t.Helper()
	lines := func(name string) []string {
		data, _ := os.ReadFile(filepath.Join(c.w.github, name))
		return slices.DeleteFunc(strings.Split(strings.TrimSpace(string(data)), "\n"), func(l string) bool { return l == "" })
	}
	pushes, changes := lines("pushes"), lines("log")
	if head == "" {
		if len(pushes) != 0 || len(changes) != 0 {
			t.Errorf("pushes %q and GitHub changes %q, want none", pushes, changes)
		}
		return
	}
	if f := strings.Fields(strings.Join(pushes, "\n")); len(pushes) != 1 || len(f) != 3 || f[1] != head || !strings.HasPrefix(f[2], "refs/heads/acp/") {
		t.Errorf("pushes %q, want one of the delivery branch at the verified commit %s", pushes, head)
	}
	if n := strings.Count(" "+strings.Join(changes, " ")+" ", " create "); n != 1 {
		t.Errorf("GitHub changes %q, want exactly one create", changes)
	}
}

func indent(text string) string {
	var b strings.Builder
	for line := range strings.Lines(strings.TrimSpace(text)) {
		b.WriteString("  " + line)
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

var (
	timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)
	tempName  = regexp.MustCompile(`/\.triage-[0-9]+/`)
	hexWord   = regexp.MustCompile(`\b[0-9a-f]{40}\b|\b[0-9a-f]{12}\b`)
)

// normalize gives the values that change from one test run to the next a
// name. Each commit gets a number in the order in which the transcript first
// names it, so that equal commits stay equal, and a short ID names its commit.
func (c *session) normalize() string {
	text := c.text.String()
	for i := 0; i < len(c.words); i += 2 {
		if c.words[i] != "" {
			text = strings.ReplaceAll(text, c.words[i], c.words[i+1])
		}
	}
	text = timestamp.ReplaceAllString(text, "<time>")
	text = tempName.ReplaceAllString(text, "/.triage-<n>/")
	// Every commit that a short ID can stand for.
	commits := strings.Fields(c.w.sh(c.w.remote, "git rev-list --all"))
	runs, _ := os.ReadDir(c.w.engine.Runs)
	for _, run := range runs {
		if repo := filepath.Join(c.w.engine.Runs, run.Name(), "repo"); exists(repo) {
			commits = append(commits, strings.Fields(c.w.sh(repo, "git rev-list --all"))...)
		}
	}
	names := map[string]string{}
	return hexWord.ReplaceAllStringFunc(text, func(hex string) string {
		if hex == strings.Repeat("0", 40) {
			return "<none>"
		}
		full := hex
		if len(hex) == 12 {
			if i := slices.IndexFunc(commits, func(commit string) bool { return strings.HasPrefix(commit, hex) }); i >= 0 {
				full = commits[i]
			} else {
				return hex
			}
		}
		name, ok := names[full]
		if !ok {
			name = fmt.Sprintf("<commit-%d>", len(names)+1)
			names[full] = name
		}
		if len(hex) == 12 {
			return name + ".short"
		}
		return name
	})
}

// compare checks the transcript against its file, or writes the file with
// -update.
func (c *session) compare(path string) {
	t := c.w.t
	t.Helper()
	got := c.normalize()
	if *update {
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, []byte(got), 0o644))
		return
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if want := string(data); got != want {
		gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
		for i := range min(len(gotLines), len(wantLines)) {
			if gotLines[i] != wantLines[i] {
				t.Fatalf("%s differs at line %d:\n got: %s\nwant: %s\n\nwhole transcript:\n%s", path, i+1, gotLines[i], wantLines[i], got)
			}
		}
		t.Fatalf("%s has %d lines, the transcript %d:\n%s", path, len(wantLines), len(gotLines), got)
	}
}

// --- The runner behind the engine ---

// legacyAttempt is attempt.json as engines before the runner marks wrote it.
type legacyAttempt struct {
	Number    int       `json:"number"`
	Entry     string    `json:"entry"`
	Publish   bool      `json:"publish"`
	Feedback  string    `json:"feedback,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

func attemptFile(s *Status, n int) string {
	return filepath.Join(s.Dir, "attempts", strconv.Itoa(n), "attempt.json")
}

// wantMark checks that an attempt names acp-runner and its journal, and
// returns the file.
func wantMark(t *testing.T, s *Status, n int) []byte {
	t.Helper()
	var a Attempt
	must(t, readJSON(attemptFile(s, n), &a))
	if a.Runner != "acp-runner" || a.StateFormat != "acp-runner-journal" {
		t.Errorf("attempt %d has runner %q and state format %q, want acp-runner and acp-runner-journal", n, a.Runner, a.StateFormat)
	}
	data, err := os.ReadFile(attemptFile(s, n))
	must(t, err)
	return data
}

// unmark turns an attempt into one from before the runner marks, and returns
// the file.
func unmark(t *testing.T, s *Status, n int) []byte {
	t.Helper()
	wantMark(t, s, n)
	var a legacyAttempt
	must(t, readJSON(attemptFile(s, n), &a))
	must(t, writeJSON(attemptFile(s, n), a))
	data, err := os.ReadFile(attemptFile(s, n))
	must(t, err)
	if strings.Contains(string(data), "runner") {
		t.Fatalf("attempt %d still names a runner:\n%s", n, data)
	}
	return data
}

func wantUnchanged(t *testing.T, s *Status, n int, want []byte) {
	t.Helper()
	if got, _ := os.ReadFile(attemptFile(s, n)); string(got) != string(want) {
		t.Errorf("attempt %d changed:\n%s\nwant:\n%s", n, got, want)
	}
}

// cli runs the built command line and returns what it printed.
func (w *world) cli(args ...string) string {
	w.t.Helper()
	cmd := exec.Command(deliverCommand(w.t), args...)
	cmd.Env = w.cliEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("deliver %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// An attempt from before the marks reads as acp-runner's: status, list and logs
// print the same, and a revision adds a marked attempt and leaves it alone.
func TestUnmarkedAttempts(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver()
	w.want(s, Pushed)
	commands := [][]string{{"status", s.ID}, {"list"}, {"logs", s.ID}}
	var before []string
	for _, args := range commands {
		before = append(before, w.cli(args...))
	}
	legacy := unmark(t, s, 1)
	for i, args := range commands {
		if got := w.cli(args...); got != before[i] {
			t.Errorf("deliver %s on an unmarked run:\n%s\nwant:\n%s", strings.Join(args, " "), got, before[i])
		}
	}

	s = w.revise(s.ID, "more", false)
	w.want(s, Pushed)
	w.wantRoles(s, "code review fix review")
	w.wantPushed(s, "good\nfixed")
	wantMark(t, s, 2)
	wantUnchanged(t, s, 1, legacy)
}

// A stopped attempt from before the marks continues with acp-runner's journal,
// so its finished steps do not run again.
func TestResumeUnmarkedAttempt(t *testing.T) {
	w := newWorld(t, "happy")
	s, release := w.startHeld()
	s, err := w.engine.Cancel(s.ID)
	must(t, err)
	w.want(s, Cancelled)
	legacy := unmark(t, s, 1)
	steps := s.Steps
	if s, err = w.engine.Status(s.ID); err != nil || fmt.Sprint(s.Steps) != fmt.Sprint(steps) {
		t.Fatalf("steps of the unmarked attempt: %v, %v; want %v", s.Steps, err, steps)
	}
	release()

	s = w.resume(s.ID, false)
	w.want(s, Pushed)
	w.wantRoles(s, "code review")
	if s.Attempt != 1 {
		t.Errorf("attempt = %d, want 1", s.Attempt)
	}
	wantUnchanged(t, s, 1, legacy)

	s = w.revise(s.ID, "more", false)
	w.want(s, Pushed)
	wantMark(t, s, 2)
	wantUnchanged(t, s, 1, legacy)
}

// A history that starts with an unmarked attempt and ends with a marked one
// resumes: a legacy dry run, revised into a marked verified attempt 2, is
// published by attempt 3 without any agent running again, and the earlier
// attempts stay as they were.
func TestResumeAcrossLegacyBoundary(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver(func(r *Request) { r.Publish = false })
	w.want(s, Verified)
	first := unmark(t, s, 1)

	s = w.revise(s.ID, "more", false)
	w.want(s, Verified)
	w.wantNothingPushed()
	if s.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", s.Attempt)
	}
	second := wantMark(t, s, 2)
	head := s.Head
	w.wantRoles(s, "code review fix review")

	s = w.resume(s.ID, true)
	w.want(s, Pushed)
	if s.Attempt != 3 {
		t.Errorf("attempt = %d, want 3", s.Attempt)
	}
	if s.Head != head {
		t.Errorf("head = %s, want attempt 2's %s", s.Head, head)
	}
	w.wantPushed(s, "good\nfixed")
	w.wantRoles(s, "code review fix review") // no agent ran again
	wantMark(t, s, 3)
	wantUnchanged(t, s, 1, first)
	wantUnchanged(t, s, 2, second)
}

// An attempt that names a runner the engine does not know is an error, not
// a guess.
func TestUnknownRunner(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver(func(r *Request) { r.Publish = false })
	w.want(s, Verified)
	var a Attempt
	must(t, readJSON(attemptFile(s, 1), &a))
	a.Runner = "other"
	must(t, writeJSON(attemptFile(s, 1), a))
	for name, call := range map[string]func() error{
		"status": func() error { _, err := w.engine.Status(s.ID); return err },
		"resume": func() error { _, err := w.engine.Resume(s.ID, true); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), `run by "other"`) {
			t.Errorf("%s: error = %v, want one that names the runner", name, err)
		}
	}
	w.wantNothingPushed()
}

func TestACPRunnerExitCodes(t *testing.T) {
	for code, want := range map[int]endKind{
		0: endDone, 1: endFailed, 2: endUnknown, 3: endChanged, 75: endStopped, 137: endStopped, -1: endStopped,
	} {
		if got := acpRunnerEnd(code); got != want {
			t.Errorf("exit code %d = %d, want %d", code, got, want)
		}
	}
}

func TestLastWords(t *testing.T) {
	for out, want := range map[string]string{
		"[runner] next: a → b\n[runner] failed: stderr:\nboom\n[runner] next: c\n": "failed: stderr:\nboom\n[runner] next: c",
		"[runner] next: a → b\n[runner] finished\n":                                "finished",
		"no runner here\n": "no runner here",
	} {
		tail := &tail{log: io.Discard}
		_, _ = tail.Write([]byte(out))
		if got := tail.lastWords(); got != want {
			t.Errorf("lastWords(%q) = %q, want %q", out, got, want)
		}
	}
}
