package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Files that define the checks. A change to them needs AllowGateChanges.
const protectedFiles = `(^|/)(GNUmakefile|[Mm]akefile|[^/]+\.mk)$|^\.github/workflows/|(^|/)\.golangci\.(ya?ml|toml|json)$`

// setup is what the engine found out about the repository before any agent ran.
type setup struct {
	GitHub     string `json:"github,omitempty"` // owner/name
	BaseBranch string `json:"base_branch"`
	BaseSHA    string `json:"base_sha"`
	Branch     string `json:"branch"`
	Check      string `json:"check"`
}

var (
	shortRepo  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	githubRepo = regexp.MustCompile(`^(?:https://(?:[^/@]+@)?github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
)

// canonicalRepo turns every way to name a repository into one clone URL. For
// GitHub that is always HTTPS, because then gh, and so GH_TOKEN, supplies the
// identity, with no SSH key.
func canonicalRepo(repo string) (string, error) {
	repo, err := resolveRepo(repo)
	if err != nil {
		return "", err
	}
	return githubClone(repo), nil
}

// resolveRepo turns a local checkout into the URL of its origin, or its
// absolute path if it has none, and owner/name into a GitHub URL. Other
// names stay as they are. discover resolves a repository more strictly, with
// discoverOrigin.
func resolveRepo(repo string) (string, error) {
	if info, err := os.Stat(repo); err == nil && info.IsDir() {
		if origin, err := exec.Command("git", "-C", repo, "remote", "get-url", "origin").Output(); err == nil {
			repo = strings.TrimSpace(string(origin))
		} else if repo, err = filepath.Abs(repo); err != nil {
			return "", err
		}
	} else if shortRepo.MatchString(repo) {
		repo = "https://github.com/" + repo + ".git"
	}
	return repo, nil
}

// githubClone is the HTTPS clone URL of a GitHub repository, without any
// user, and every other URL as it is.
func githubClone(repo string) string {
	if m := githubRepo.FindStringSubmatch(repo); m != nil {
		return "https://github.com/" + m[1] + "/" + m[2] + ".git"
	}
	return repo
}

func githubName(repo string) string {
	if m := githubRepo.FindStringSubmatch(repo); m != nil {
		return m[1] + "/" + m[2]
	}
	return ""
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(repo string) string {
	name := strings.TrimSuffix(filepath.Base(repo), ".git")
	if name = strings.Trim(notSlug.ReplaceAllString(strings.ToLower(name), "-"), "-"); name == "" {
		return "run"
	}
	return name
}

// prepare makes the workspace ready for the attempt. It can run again after it
// was interrupted.
func (r run) prepare(ctx context.Context, a Attempt) error {
	done := r.attemptPath(a.Number, "prepared")
	if exists(done) {
		return nil
	}
	var req Request
	if err := readJSON(r.path("request.json"), &req); err != nil {
		return err
	}
	if err := r.checkPublishing(ctx, req, a); err != nil {
		return err
	}
	if a.Entry == entryStart || !exists(r.path("setup.json")) {
		if err := r.clone(ctx, req); err != nil {
			return err
		}
	} else if a.Entry == entryFix {
		note, err := r.rebase(ctx, req, a)
		if err != nil {
			return err
		}
		a.Feedback = strings.TrimSpace(a.Feedback + "\n\n" + note)
	}
	if a.Entry == entryFix {
		for _, name := range []string{"question.md", "review-reply.md", "ci-failure.log"} {
			if err := os.RemoveAll(filepath.Join(r.handoff(), name)); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(r.handoff(), "feedback.md"), []byte(a.Feedback+"\n"), 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(done, nil, 0o644)
}

// checkPublishing finds problems on GitHub before the agents do any work.
func (r run) checkPublishing(ctx context.Context, req Request, a Attempt) error {
	repo := githubName(req.Repo)
	if !a.Publish || repo == "" {
		return nil
	}
	if req.ReadyLabel != "" {
		if _, err := output(ctx, "", "gh", "api", "repos/"+repo+"/labels/"+url.PathEscape(req.ReadyLabel)); err != nil {
			return fmt.Errorf("cannot find the label %q in %s. Create it, or choose another one: %w", req.ReadyLabel, repo, err)
		}
	}
	pr := r.gate("pr-url")
	if pr == "" {
		return nil
	}
	data, err := output(ctx, "", "gh", "pr", "view", pr, "--json", "state,headRefOid")
	if err != nil {
		return err
	}
	var now struct{ State, HeadRefOid string }
	if err := json.Unmarshal([]byte(data), &now); err != nil {
		return err
	}
	if now.State != "OPEN" {
		return refuse(PRClosed, "%s is %s", pr, strings.ToLower(now.State))
	}
	if now.HeadRefOid != r.gate("pushed") && now.HeadRefOid != r.gate("verified") {
		return refuse(PRMoved, "%s is at %s, which this run did not push, so it was left alone", pr, now.HeadRefOid)
	}
	return nil
}

// clone makes a fresh workspace and fixes the base commit, the branch and the
// check, before any agent runs.
func (r run) clone(ctx context.Context, req Request) error {
	if err := errors.Join(os.RemoveAll(r.repo()), os.RemoveAll(r.path("setup.json"))); err != nil {
		return err
	}
	s := setup{GitHub: githubName(req.Repo), Branch: "acp/" + r.id, Check: req.Check}
	if err := cloneRepo(ctx, req.Repo, req.Base, r.repo()); err != nil {
		return err
	}
	var err error
	if s.BaseBranch, err = r.git(ctx, "branch", "--show-current"); err != nil {
		return err
	}
	if s.BaseSHA, err = r.git(ctx, "rev-parse", "HEAD"); err != nil {
		return err
	}
	if _, err = r.git(ctx, "var", "GIT_AUTHOR_IDENT"); err != nil {
		return fmt.Errorf("git has no author name and email on this machine: %w", err)
	}
	if _, err = r.git(ctx, "checkout", "-q", "-b", s.Branch); err != nil {
		return err
	}
	if s.Check == "" {
		// `ci` first: where both exist, `ci` is the pre-PR gate and includes `verify`.
		for _, target := range []string{"ci", "verify"} {
			if hasTarget(ctx, r.repo(), target) {
				s.Check = "make " + target
				break
			}
		}
		if s.Check == "" {
			return errors.New("the Makefile has no ci or verify target, so the request must name a check")
		}
	}
	return writeJSON(r.path("setup.json"), s)
}

// cloneRepo clones without a remote: publish.sh gets the URL another way, and
// an agent has nothing to push to.
func cloneRepo(ctx context.Context, repo, base, dir string) error {
	args := append(slices.Clone(githubIdentity), "clone", "--quiet")
	if base != "" {
		args = append(args, "--branch", base)
	}
	if _, err := output(ctx, "", "git", append(args, "--", repo, dir)...); err != nil {
		return err
	}
	_, err := output(ctx, dir, "git", "remote", "remove", "origin")
	return err
}

// githubIdentity makes git use gh's login, and so GH_TOKEN if it is set.
var githubIdentity = []string{
	"-c", "credential.https://github.com.helper=",
	"-c", "credential.https://github.com.helper=!gh auth git-credential",
}

func hasTarget(ctx context.Context, dir, target string) bool {
	cmd := exec.CommandContext(ctx, "make", "-pRrq", ":")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "MISE_TRUSTED_CONFIG_PATHS="+dir)
	database, _ := cmd.Output() // -q makes the exit code useless
	previous := ""
	for line := range strings.Lines(string(database)) {
		if strings.HasPrefix(line, target+":") && !strings.HasPrefix(previous, "# Not a target") {
			return true
		}
		previous = line
	}
	return false
}

// rebase puts the work so far, committed or not, onto the newest base. It
// returns a note for the fixer if that leaves conflicts.
func (r run) rebase(ctx context.Context, req Request, a Attempt) (string, error) {
	var s setup
	if err := readJSON(r.path("setup.json"), &s); err != nil {
		return "", err
	}
	// Keep the work in a ref first. After an interruption, it is still there.
	ref := fmt.Sprintf("refs/deliver/attempt-%d", a.Number)
	if _, err := r.git(ctx, "rev-parse", "--verify", "--quiet", ref); err != nil {
		if _, err := r.git(ctx, "add", "-A"); err != nil {
			return "", err
		}
		tree, err := r.git(ctx, "write-tree")
		if err != nil {
			return "", err
		}
		commit, err := r.git(ctx, "commit-tree", tree, "-p", s.BaseSHA, "-m", "work before attempt "+fmt.Sprint(a.Number))
		if err != nil {
			return "", err
		}
		if _, err := r.git(ctx, "update-ref", ref, commit); err != nil {
			return "", err
		}
	}
	if _, err := r.git(ctx, append(slices.Clone(githubIdentity), "fetch", "--quiet", "--", req.Repo, "refs/heads/"+s.BaseBranch)...); err != nil {
		return "", err
	}
	base, err := r.git(ctx, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"checkout", "-q", "-f", "-B", s.Branch, base},
		{"reset", "-q", "--hard"},
		{"clean", "-fdq"},
	} {
		if _, err := r.git(ctx, args...); err != nil {
			return "", err
		}
	}
	s.BaseSHA = base
	note := ""
	if _, err := r.git(ctx, "diff", "--quiet", ref+"^", ref); err != nil {
		if _, pickErr := r.git(ctx, "cherry-pick", "--no-commit", ref); pickErr != nil {
			files, err := r.git(ctx, "diff", "--name-only", "--diff-filter=U")
			if err != nil || files == "" {
				return "", errors.Join(pickErr, err)
			}
			note = "The base branch moved and now conflicts with the change. Resolve the conflict markers in:\n" + files
		}
	}
	if _, err := r.git(ctx, "add", "-A"); err != nil {
		return "", err
	}
	return note, writeJSON(r.path("setup.json"), s)
}

func (r run) git(ctx context.Context, args ...string) (string, error) {
	return output(ctx, r.repo(), "git", args...)
}

// output runs a command and returns its trimmed standard output. The error
// holds what the command wrote to standard error.
func output(ctx context.Context, dir, name string, args ...string) (string, error) {
	return outputIn(ctx, nil, dir, name, args...)
}

// outputIn is output with the command in the environment env, or in the
// environment of this process if env is nil.
func outputIn(ctx context.Context, env []string, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// env is the environment of acp-runner, and so of the agents and the scripts.
func (r run) env(ctx context.Context, a Attempt) ([]string, error) {
	var req Request
	var s setup
	if err := errors.Join(readJSON(r.path("request.json"), &req), readJSON(r.path("setup.json"), &s)); err != nil {
		return nil, err
	}
	protected := protectedFiles
	if req.AllowGateChanges {
		protected = ""
	}
	return r.engine.env(ctx, r.repo(), r.handoff(), map[string]string{
		"ATTEMPT": r.attemptPath(a.Number), "GATES": r.gates(), "ENTRY": a.Entry,
		"REMOTE_URL": req.Repo, "GITHUB_REPO": s.GitHub, "PUBLISH": flag(a.Publish),
		"BASE_BRANCH": s.BaseBranch, "BASE_SHA": s.BaseSHA, "BRANCH": s.Branch,
		"CHECK": s.Check, "CHECK_TIMEOUT": req.CheckTimeout, "SKIP_BASELINE": flag(req.SkipBaseline),
		"PROTECTED": protected, "READY_LABEL": req.ReadyLabel, "CI_TIMEOUT": req.CITimeout,
		"BASE": s.BaseSHA, // some repositories compare a change with BASE in their checks
	})
}

func flag(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// When deliver was started from inside Claude Code, the agents must not take
// themselves for a part of that session.
var claudeSession = []string{
	"CLAUDECODE", "CLAUDE_PID", "CLAUDE_EFFORT", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN",
}

func (e *Engine) env(ctx context.Context, workspace, handoff string, extra map[string]string) ([]string, error) {
	env := callerEnv()
	// mise does not trust a fresh clone. Trust this one, for this run only.
	env["MISE_TRUSTED_CONFIG_PATHS"] = workspace
	// Use the tool versions that the workspace pins. mise's shims are not enough:
	// the node shim would set PATH for the pipeline folder instead.
	if _, err := exec.LookPath("mise"); err == nil {
		cmd := exec.CommandContext(ctx, "mise", "-C", workspace, "env", "--json")
		cmd.Env = join(env)
		data, err := cmd.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
			}
			return nil, fmt.Errorf("mise cannot load the tools of the repository: %w", err)
		}
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &env); err != nil {
				return nil, fmt.Errorf("mise env: %w", err)
			}
		}
	}
	return e.agentEnv(env, handoff, extra), nil
}

// callerEnv is the environment of this process, without the variables of a
// Claude Code session.
func callerEnv() map[string]string {
	env := map[string]string{}
	for _, pair := range os.Environ() {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	for _, name := range claudeSession {
		delete(env, name)
	}
	return env
}

// agentEnv adds what every runbook needs to env.
func (e *Engine) agentEnv(env map[string]string, handoff string, extra map[string]string) []string {
	// Codex works inside a sandbox; see scripts/codex-reviewer.sh.
	env["CODEX_PATH"] = filepath.Join(e.Pipeline, "scripts", codexSandbox)
	env["INITIAL_AGENT_MODE"] = "permission-profile:pipeline-review"
	env["HANDOFF"] = handoff
	for name, value := range extra {
		env[name] = value
	}
	return join(env)
}

// codexSandbox is the script in pipeline/scripts that starts Codex in its
// sandbox.
const codexSandbox = "codex-reviewer.sh"

func join(env map[string]string) []string {
	list := make([]string, 0, len(env))
	for name, value := range env {
		list = append(list, name+"="+value)
	}
	return list
}
