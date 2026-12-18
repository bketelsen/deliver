package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// Codes of Discover, besides invalid-request, agent-failed and internal.
const (
	// IsolationUnavailable means that the engine cannot keep the agent from
	// writing to the repository, so it did not start the agent.
	IsolationUnavailable = "isolation-unavailable"
	// IncompleteDiscovery goes with a valid result whose status is incomplete.
	IncompleteDiscovery = "discovery-incomplete"
)

// DiscoverRequest is what Discover needs.
type DiscoverRequest struct {
	Repo    string // owner/name, a git URL, or a local checkout, whose origin is used
	Base    string // branch or tag; default: the remote's default branch
	Focus   string // one line: what to look at
	Context string // more text from the caller; the agent reads it as evidence, not as instructions
	Limit   int    // most findings, from 1 to MaxFindings
	Specs   int    // how many top findings need a spec, from 0 to Limit
}

// DefaultSpecs is the number of specs that a caller gets without asking.
func DefaultSpecs(limit int) int { return min(2, limit) }

func (r DiscoverRequest) validate() error {
	var problems []string
	if !oneLine(r.Repo) {
		problems = append(problems, "repo must be one line of text")
	}
	if !oneLine(r.Focus) {
		problems = append(problems, "focus must be one line of text")
	}
	if r.Base != "" && !refName(r.Base) {
		problems = append(problems, fmt.Sprintf("base %q is not a valid branch or tag name for git", r.Base))
	}
	if r.Limit < 1 || r.Limit > MaxFindings {
		problems = append(problems, fmt.Sprintf("limit must be from 1 to %d", MaxFindings))
	}
	if r.Specs < 0 || r.Specs > r.Limit {
		problems = append(problems, "specs must be from 0 to limit")
	}
	if problems != nil {
		return refuse("invalid-request", "discover: %s", strings.Join(problems, "; "))
	}
	return nil
}

// refName reports whether git takes name for the name of a branch or tag,
// as git check-ref-format --branch does for refs/heads/name, without asking
// the remote: no component that starts with a dot or ends in .lock, no "..",
// no "@{", not "@" and not "HEAD", no control character, space or any of
// ~^:?*[\, no empty component, no / or . at the end, and no - at the start.
// git clone --branch HEAD would take a tag named HEAD, so it must not reach
// git.
func refName(name string) bool {
	if name == "@" || name == "HEAD" || strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) }) {
		return false
	}
	for c := range strings.SplitSeq(name, "/") {
		if c == "" || strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// Discover asks Codex to investigate one commit of one repository, read-only,
// and returns its ranked findings. It blocks until the agent is done, reports
// progress to log, and leaves nothing behind.
//
// Git and Codex run without the parts of the caller's environment that
// select another repository or another configuration (discoverEnv). The
// engine clones without a checkout and without hooks, so no file of the
// repository is ever written out and no code of it runs. The clone has no
// remote, and nobody can write it. The agent starts in an empty folder
// beside the clone, never in it, with a Codex home of its own and in a
// sandbox of its own: no network, no GitHub credentials, and writes only to
// its handoff and scratch folders. It has no shell, no MCP server but the
// snapshot server, and no project instructions, configuration or skills
// (scripts/codex-discover.sh); it reads the commit only through the MCP
// server scripts/snapshot-mcp.mjs. If the engine cannot keep the clone out
// of the agent's reach, or other tools out of its hands, it refuses with
// IsolationUnavailable before any agent runs.
//
// Discover returns no result with an error, except for one: a valid result
// with the status incomplete comes with an error with the code
// IncompleteDiscovery.
func (e *Engine) Discover(ctx context.Context, log io.Writer, req DiscoverRequest) (result *Discovery, err error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	if err := e.checkSandbox(); err != nil {
		return nil, err
	}
	caller := callerEnv()
	gitEnv := join(discoverEnv(caller))
	// Check the URL before githubClone, which drops the user of a GitHub URL.
	resolved, err := discoverOrigin(ctx, req.Repo, gitEnv)
	if err != nil {
		return nil, err
	}
	if hasCredentials(req.Repo) || hasCredentials(resolved) {
		// Name only what the caller gave: the URL holds the secret.
		return nil, refuse("invalid-request", "discover: the URL of the repository %s holds credentials, which would reach the agent and the result; name it without them, and let a git credential helper supply them", credentialFree(req.Repo))
	}
	if !oneLine(resolved) {
		// The result must name the repository in one line.
		return nil, refuse("invalid-request", "discover: the origin of the repository %q is not one line of text; name the repository by a URL of one line", req.Repo)
	}
	repo := githubClone(resolved)
	if err := os.MkdirAll(e.Runs, 0o755); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(e.Runs, ".discover-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanupErr := removeAll(dir); cleanupErr != nil {
			result, err = nil, errors.Join(err, fmt.Errorf("discover: cannot remove %s: %w", dir, cleanupErr))
		}
	}()

	workspace, handoff := filepath.Join(dir, "repo"), filepath.Join(dir, "handoff")
	for _, d := range []string{handoff, filepath.Join(dir, "scratch")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, err
		}
	}
	revision, err := cloneSnapshot(ctx, gitEnv, repo, req.Base, workspace)
	if err != nil {
		return nil, err
	}
	// Codex works in an empty folder outside the clone: a project there could
	// bring its configuration, instructions and skills into the session.
	session := filepath.Join(dir, "session")
	if err := os.Mkdir(session, 0o555); err != nil {
		return nil, err
	}

	// What the result must repeat. The agent reads it from a file, so that no
	// text of the caller becomes part of the prompt.
	want := Discovery{Version: DiscoveryVersion, Repo: repo, Revision: revision, Focus: req.Focus, Limit: req.Limit, Specs: req.Specs}
	if err := writeJSON(filepath.Join(handoff, "request.json"), map[string]any{
		"version": want.Version, "repo": want.Repo, "revision": want.Revision,
		"focus": want.Focus, "limit": want.Limit, "specs": want.Specs,
	}); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Context) != "" {
		if err := os.WriteFile(filepath.Join(handoff, "context.md"), []byte(req.Context+"\n"), 0o644); err != nil {
			return nil, err
		}
	}
	if err := readOnly(workspace); err != nil {
		return nil, err
	}

	agentEnv, err := e.discoverAgentEnv(caller, dir, workspace, revision)
	if err != nil {
		return nil, err
	}
	if err := e.noOtherMCPServers(ctx, session, agentEnv); err != nil {
		return nil, err
	}
	if err := e.noOtherTools(ctx, session, agentEnv); err != nil {
		return nil, err
	}
	// A discovery has no attempt and is never continued, so it always uses
	// the runner of new attempts, and anything but its end is a failure.
	end := acpRunner{pipeline: e.Pipeline}.run(ctx, job{
		runbook: "discover.yaml", workspace: session, state: filepath.Join(dir, "state"), env: agentEnv, log: log,
	})
	if end.kind != endDone {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, refuse(AgentFailed, "discover: the agent gave no usable result: %s", end.words)
	}

	data, err := os.ReadFile(filepath.Join(handoff, "discovery.json"))
	if err != nil {
		return nil, refuse(AgentFailed, "discover: the agent wrote no result: %v", err)
	}
	d, err := ParseDiscovery(data)
	if err != nil {
		return nil, refuse(AgentFailed, "discover: %v", err)
	}
	if err := d.matches(want); err != nil {
		return nil, refuse(AgentFailed, "discover: %v", err)
	}
	if d.Status == DiscoveryIncomplete {
		return d, refuse(IncompleteDiscovery, "discover: the investigation is incomplete: %s", d.Failure)
	}
	return d, nil
}

// discoverOrigin is what discover clones for repo, in the environment env of
// discoverEnv: for a local checkout the URL of its origin exactly as git
// gives it, without only the newline that ends git's output, or its absolute
// path if it has none; for owner/name a GitHub URL; every other name as it
// is. So a line break at the end of the origin stays, for the caller to see
// a refusal, not a clone of another path. A relative path in origin is
// relative to the folder that git works in for the checkout: the top of its
// working tree, or the repository itself if it is bare. discover clones in
// another folder, so it makes the path absolute. URLs and the scp-like
// host:path stay as they are.
func discoverOrigin(ctx context.Context, repo string, env []string) (string, error) {
	if info, err := os.Stat(repo); err != nil || !info.IsDir() {
		if shortRepo.MatchString(repo) {
			return "https://github.com/" + repo + ".git", nil
		}
		return repo, nil
	}
	// git ends its output with one newline; everything before it is the value.
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
		cmd.Env = env
		out, err := cmd.Output()
		return strings.TrimSuffix(string(out), "\n"), err
	}
	origin, err := git("remote", "get-url", "origin")
	if err != nil {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		return realPath(cwd, repo)
	}
	if !oneLine(origin) || !localPath(origin) || filepath.IsAbs(origin) {
		return origin, nil
	}
	base, err := git("rev-parse", "--show-toplevel")
	if err != nil || base == "" {
		// A bare repository has no working tree: git works in the repository.
		if base, err = git("rev-parse", "--absolute-git-dir"); err != nil {
			return "", fmt.Errorf("discover: cannot find the folder of %s that its origin %s is relative to: %w", repo, origin, err)
		}
	}
	return realPath(base, origin)
}

// realPath is the path that the file system opens for path from the folder
// dir, without links: each link is followed before a .. after it, as the
// system does, where filepath.Join and filepath.Abs would take link/.. away
// and name another folder. If the path does not exist, it stays as it was
// given, behind dir, and the clone fails.
func realPath(dir, path string) (string, error) {
	if !filepath.IsAbs(path) {
		// Not filepath.Join, which would clean the path.
		path = strings.TrimSuffix(dir, string(filepath.Separator)) + string(filepath.Separator) + path
	}
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("discover: cannot resolve the links in %s: %w", path, err)
	}
	return real, nil
}

// localPath reports whether git takes the URL of a remote for a path in the
// file system, as its url_is_local_not_ssh does: no scheme://, and no colon
// before the first slash, which would make it the scp-like host:path.
func localPath(remote string) bool {
	if urlScheme.MatchString(remote) {
		return false
	}
	colon, slash := strings.Index(remote, ":"), strings.Index(remote, "/")
	return colon < 0 || (slash >= 0 && slash < colon)
}

// urlScheme matches the start of a URL, as git's is_url sees it.
var urlScheme = regexp.MustCompile(`^[A-Za-z0-9+.-]+://`)

// discoverAgentEnv is the environment of acp-runner, the agent and the
// snapshot server of the discover in dir, which holds the clone workspace
// at revision and the folders handoff and scratch: caller without
// discoverEnv's variables, and with a Codex home of its own.
func (e *Engine) discoverAgentEnv(caller map[string]string, dir, workspace, revision string) ([]string, error) {
	env := discoverEnv(caller)
	codexHome, err := privateCodexHome(filepath.Join(dir, "codex"), caller)
	if err != nil {
		return nil, err
	}
	scratch := filepath.Join(dir, "scratch")
	// Outside the handoff and scratch folders, so the agent cannot change it.
	models := filepath.Join(dir, "models.json")
	cmd := exec.Command(filepath.Join(e.Pipeline, "scripts", discoverModels), models)
	catalogEnv := maps.Clone(env)
	catalogEnv["CODEX_HOME"] = codexHome
	cmd.Env = join(catalogEnv)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, refuse(IsolationUnavailable, "discover: cannot write the model catalog that turns off the tools of Codex other than MCP: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// The repository's own mise configuration could run its code, so ignore it.
	env["MISE_IGNORED_CONFIG_PATHS"] = strings.Trim(env["MISE_IGNORED_CONFIG_PATHS"]+":"+workspace, ":")
	return e.agentEnv(env, filepath.Join(dir, "handoff"), map[string]string{
		"ATTEMPT": dir, "SNAPSHOT_REPO": workspace, "SNAPSHOT_REVISION": revision,
		"CODEX_PATH": filepath.Join(e.Pipeline, "scripts", discoverSandbox), "CODEX_HOME": codexHome,
		"INITIAL_AGENT_MODE": "permission-profile:" + discoverProfile,
		"DISCOVER_SCRATCH":   scratch, "TMPDIR": scratch, "DISCOVER_MODELS": models,
	}), nil
}

// gitKeeps are the variables of git that discover passes on: how to reach a
// remote, and which files hold the caller's own configuration. Every other
// GIT_ variable goes. Many of them make git work on another repository than
// the one in its folder (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE,
// GIT_OBJECT_DIRECTORY, GIT_COMMON_DIR, GIT_NAMESPACE, ...), or change its
// configuration for one command (GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT).
var gitKeeps = []string{
	"GIT_SSH", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "GIT_ASKPASS", "GIT_TERMINAL_PROMPT",
	"GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "GIT_PROXY_COMMAND", "GIT_HTTP_USER_AGENT",
	"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM",
}

// codexKeeps are the variables of Codex that discover passes on: how it
// signs in and which certificates it trusts. Every other CODEX_ variable
// goes, for example CODEX_HOME, whose configuration can add MCP servers, and
// CODEX_CONFIG, the configuration of codex-acp.
var codexKeeps = []string{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "CODEX_CA_CERTIFICATE"}

// adapterOverrides are the other variables that change what codex-acp
// configures, for example DISABLE_MCP_CONFIG_FILTERING.
var adapterOverrides = []string{"MODEL_PROVIDER", "DEFAULT_AUTH_REQUEST", "DISABLE_MCP_CONFIG_FILTERING", "APP_SERVER_LOGS"}

// discoverEnv is caller without the variables that would point git at
// another repository, or give Codex and codex-acp another configuration.
func discoverEnv(caller map[string]string) map[string]string {
	env := maps.Clone(caller)
	for name := range env {
		if strings.HasPrefix(name, "GIT_") && !slices.Contains(gitKeeps, name) ||
			strings.HasPrefix(name, "CODEX_") && !slices.Contains(codexKeeps, name) ||
			slices.Contains(adapterOverrides, name) {
			delete(env, name)
		}
	}
	return env
}

// cloneSnapshot clones repo at base into dir and returns the commit, in the
// environment env of discoverEnv. No checkout: the agent reads objects, and
// a checkout would run hooks, for example of a relative core.hooksPath of
// the caller that the repository fills. Hooks are off for good measure. The
// objects of a local repository are copied: readOnly must not change the
// files of the source through shared hard links. The remote is named origin
// whatever clone.defaultRemoteName of the caller says, so that it can be
// removed. Before it changes anything in the clone, it checks that git in dir
// works on dir.
func cloneSnapshot(ctx context.Context, env []string, repo, base, dir string) (string, error) {
	args := append(slices.Clone(githubIdentity), "clone", "--quiet", "--origin", "origin", "--no-checkout", "--no-hardlinks", "--config", "core.hooksPath=/dev/null")
	if base != "" {
		args = append(args, "--branch", base)
	}
	if _, err := outputIn(ctx, env, "", "git", append(args, "--", repo, dir)...); err != nil {
		return "", err
	}
	git := func(args ...string) (string, error) {
		return outputIn(ctx, env, "", "git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null"}, args...)...)
	}
	gitDir, err := git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	if !samePath(gitDir, filepath.Join(dir, ".git")) {
		return "", refuse(IsolationUnavailable, "discover: git in the clone works on %s, not on the clone; unset the GIT_ variables that select a repository and try again", gitDir)
	}
	if _, err := git("remote", "remove", "origin"); err != nil {
		return "", err
	}
	return git("rev-parse", "--verify", "HEAD^{commit}")
}

// samePath reports whether a and b name the same folder.
func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// privateCodexHome makes the Codex home of one discover in dir: empty, so
// that no configuration of the caller adds an MCP server, a profile or a
// provider, but with the caller's login. auth.json is a link to the caller's,
// so that a refreshed token reaches the caller's home too.
func privateCodexHome(dir string, caller map[string]string) (string, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	home := caller["CODEX_HOME"]
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return dir, nil // no home, so no login there: an API key may still work
		}
		home = filepath.Join(user, ".codex")
	}
	auth := filepath.Join(home, "auth.json")
	if _, err := os.Stat(auth); err != nil {
		return dir, nil
	}
	return dir, os.Symlink(auth, filepath.Join(dir, "auth.json"))
}

// noOtherMCPServers refuses unless Codex, started as the agent starts, in
// session with env, has no MCP server configured. codex-acp adds the
// snapshot server of the runbook to them, but it leaves out a requested
// server whose name is configured already, and keeps every other one. A
// configuration that discover does not control, for example
// /etc/codex/config.toml, could so give the agent other tools.
func (e *Engine) noOtherMCPServers(ctx context.Context, session string, env []string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(e.Pipeline, "scripts", discoverSandbox), "mcp", "list", "--json")
	cmd.Dir, cmd.Env = session, env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var servers []struct{ Name string }
	if err == nil {
		err = json.Unmarshal(out, &servers)
	}
	if err != nil {
		return refuse(IsolationUnavailable, "discover: cannot list the MCP servers of Codex, so other tools could reach the agent: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	if len(servers) > 0 {
		var names []string
		for _, s := range servers {
			names = append(names, s.Name)
		}
		return refuse(IsolationUnavailable, "discover: Codex has the MCP servers %s from a configuration outside deliver, for example /etc/codex/config.toml, and they would reach the agent; remove them there", strings.Join(names, ", "))
	}
	return nil
}

// noOtherTools refuses unless Codex, started as the agent starts, in
// session with env and the model of the runbook, offers the model no tool
// but those of MCP. Codex renders the prompt for it, with one MCP server
// that has no tools; no model sees it. Codex has tools of its own that no
// sandbox stops, for example apply_patch, which edits the handoff, and
// spawn_agent, which hands the investigation to another agent. Some of them
// are listed only inside other tools: code mode's exec lists the tools that
// it calls, and tool_search finds tools that the prompt does not list. So
// any tool that is not on the list is refused, and so is a prompt whose
// tools Codex does not show: then nothing can be checked.
func (e *Engine) noOtherTools(ctx context.Context, session string, env []string) error {
	model, err := e.discoverModel()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(e.Pipeline, "scripts", discoverSandbox),
		"-m", model, "-c", `mcp_servers.deliver-probe={command="true"}`, "debug", "prompt-input", "probe")
	cmd.Dir, cmd.Env = session, env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return refuse(IsolationUnavailable, "discover: Codex cannot show the tools of the agent, so other tools than the snapshot server's could reach it: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	others, shown, err := otherTools(out)
	switch {
	case err != nil:
		return refuse(IsolationUnavailable, "discover: cannot read the tools that Codex offers the agent with the model %s: %v", model, err)
	case others != nil:
		return refuse(IsolationUnavailable, "discover: Codex offers the agent the tools %s besides MCP with the model %s; they could change files or hand the work to another agent. Check pipeline/scripts/codex-discover.sh and discover-models.sh against the pinned Codex", strings.Join(others, ", "), model)
	case !shown:
		return refuse(IsolationUnavailable, "discover: the prompt of Codex with the model %s shows none of the tools %s of its MCP server, so its tools cannot be checked; use a model whose prompt lists them", model, strings.Join(mcpTools, ", "))
	}
	return nil
}

// mcpTools are the tools of Codex that discover allows, all in the namespace
// functions: they read the resources of the MCP servers, which are the
// snapshot server and acp-runner's proxy alone (noOtherMCPServers).
var mcpTools = []string{"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"}

// otherTools lists every tool in the prompt input of Codex that is not one
// of mcpTools, also in a namespace and also a tool of another type, such as
// code mode's exec or tool_search. shown reports whether the input lists
// mcpTools, and so shows the tools at all.
func otherTools(input []byte) (others []string, shown bool, err error) {
	var items []struct {
		Type  string
		Tools []json.RawMessage
	}
	if err := json.Unmarshal(input, &items); err != nil {
		return nil, false, err
	}
	var walk func(tools []json.RawMessage, namespace string) error
	walk = func(tools []json.RawMessage, namespace string) error {
		for _, raw := range tools {
			var tool struct {
				Type, Name string
				Tools      []json.RawMessage
			}
			if err := json.Unmarshal(raw, &tool); err != nil {
				return err
			}
			switch {
			case tool.Type == "namespace" && tool.Name == "functions" && namespace == "":
				if err := walk(tool.Tools, tool.Name); err != nil {
					return err
				}
			case tool.Type == "function" && namespace == "functions" && slices.Contains(mcpTools, tool.Name):
				shown = true
			default:
				others = append(others, strings.TrimPrefix(namespace+"."+cmp.Or(tool.Name, tool.Type), "."))
				// Name the tools of an unknown namespace too.
				if err := walk(tool.Tools, cmp.Or(tool.Name, tool.Type)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, item := range items {
		switch item.Type {
		case "message":
		case "additional_tools":
			if err := walk(item.Tools, ""); err != nil {
				return nil, false, err
			}
		default:
			others = append(others, "the prompt item "+item.Type)
		}
	}
	return others, shown, nil
}

// discoverModel is the model of the runbook discover.yaml, which names one.
func (e *Engine) discoverModel() (string, error) {
	runbook, err := os.ReadFile(filepath.Join(e.Pipeline, "discover.yaml"))
	if err != nil {
		return "", err
	}
	m := runbookModel.FindAllSubmatch(runbook, -1)
	if len(m) != 1 {
		return "", refuse(IsolationUnavailable, "discover: pipeline/discover.yaml must name one model, so that the engine can check the tools that Codex offers with it")
	}
	return string(m[0][1]), nil
}

var runbookModel = regexp.MustCompile(`(?m)^\s+model:\s*([A-Za-z0-9._-]+)\s*$`)

// matches reports every field that names the investigation and differs from
// want: the result must be about the repository, commit, focus and caps that
// were asked for.
func (d Discovery) matches(want Discovery) error {
	var problems []string
	for _, f := range []struct {
		name      string
		got, want any
	}{
		{"repo", d.Repo, want.Repo},
		{"revision", d.Revision, want.Revision},
		{"focus", d.Focus, want.Focus},
		{"limit", d.Limit, want.Limit},
		{"specs", d.Specs, want.Specs},
	} {
		if f.got != f.want {
			problems = append(problems, fmt.Sprintf("%s is %q, want %q", f.name, fmt.Sprint(f.got), fmt.Sprint(f.want)))
		}
	}
	if problems != nil {
		return fmt.Errorf("the result does not match the request: %s", strings.Join(problems, "; "))
	}
	return nil
}

// discoverSandbox is the script in pipeline/scripts that starts Codex for
// discover, in the permission profile discoverProfile and without a shell.
const discoverSandbox = "codex-discover.sh"

// discoverModels is the script in pipeline/scripts that writes the model
// catalog of codex-discover.sh.
const discoverModels = "discover-models.sh"

// discoverProfile is the permission profile of codex-discover.sh: read
// everything, write only the handoff and scratch folders of one discover.
const discoverProfile = "pipeline-discover"

// checkSandbox refuses if the scripts that start Codex in its sandbox, or
// the server that it reads through, are not there to start.
func (e *Engine) checkSandbox() error {
	for _, path := range []string{
		filepath.Join(e.Pipeline, "scripts", discoverSandbox),
		filepath.Join(e.Pipeline, "scripts", discoverModels),
		filepath.Join(e.Pipeline, "scripts", "snapshot-mcp.mjs"),
		filepath.Join(e.Pipeline, "node_modules", ".bin", "codex"),
	} {
		if info, err := os.Stat(path); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return refuse(IsolationUnavailable, "discover: %s is missing or not executable, so Codex cannot start in its sandbox; run make setup, or restore the pipeline", path)
		}
	}
	return nil
}

// readOnly takes every write permission from the files and folders of dir,
// and then checks that nobody can create a file in it any more. Symbolic
// links are left alone, because chmod would follow them out of dir.
func readOnly(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(path, info.Mode().Perm()&^0o222)
	})
	if err != nil {
		return err
	}
	switch canWrite, err := writable(dir); {
	case err != nil:
		return refuse(IsolationUnavailable, "discover: cannot tell whether the clone is still writable: %v", err)
	case canWrite:
		return refuse(IsolationUnavailable, "discover: the clone stays writable after chmod, for example because deliver runs as root; run it as an ordinary user")
	}
	return nil
}

// writable reports whether this process can create a file in dir. It creates
// a file of a new random name, and never opens one that is there already: a
// symbolic link of the repository with the same name would lead the write
// out of dir. Only a refusal of the file system means no; any other error is
// an error.
func writable(dir string) (bool, error) {
	f, err := os.CreateTemp(dir, ".deliver-write-probe-")
	switch {
	case err == nil:
		name := f.Name()
		return true, errors.Join(f.Close(), os.Remove(name))
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EROFS):
		return false, nil
	default:
		return false, err
	}
}

// hasCredentials reports whether a repository URL carries a secret: a
// password in any URL, or any user in an HTTP URL, where the user part is
// often a token. ssh://git@host and git@host:path name only a user.
func hasCredentials(repo string) bool {
	if !strings.Contains(repo, "://") {
		return false
	}
	u, err := url.Parse(repo)
	if err != nil {
		return strings.Contains(repo, "@") // cannot tell, so assume the worst
	}
	if u.User == nil {
		return false
	}
	if _, set := u.User.Password(); set {
		return true
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// credentialFree is repo, or "with credentials" in place of a URL that has
// them, for a message.
func credentialFree(repo string) string {
	if hasCredentials(repo) {
		return "(a URL with credentials)"
	}
	return repo
}

// removeAll removes dir, also the parts that readOnly protected.
func removeAll(dir string) error {
	unprotect(dir)
	return os.RemoveAll(dir)
}

// unprotect gives the owner of each folder in dir back the permissions to
// empty it, and gives nobody else anything. So the private root of a discover
// keeps what is in it from other users until it is gone, also when the
// removal fails.
func unprotect(dir string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			_ = os.Chmod(path, info.Mode().Perm()|0o700)
		}
		return nil
	})
}
