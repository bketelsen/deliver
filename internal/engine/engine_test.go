package engine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	os.Exit(m.Run())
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
	for _, name := range []string{"deliver.yaml", "triage.yaml"} {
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
