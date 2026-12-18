package engine

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The tests of `deliver discover` with the fake agent are in cmd/deliver.

func TestDiscoverRequestLimits(t *testing.T) {
	ok := DiscoverRequest{Repo: "acme/widget", Focus: "errors", Limit: 5, Specs: 2}
	must(t, ok.validate())
	for name, change := range map[string]func(*DiscoverRequest){
		"no repo":          func(r *DiscoverRequest) { r.Repo = "" },
		"no focus":         func(r *DiscoverRequest) { r.Focus = " " },
		"two-line focus":   func(r *DiscoverRequest) { r.Focus = "a\nb" },
		"limit 0":          func(r *DiscoverRequest) { r.Limit = 0 },
		"limit over max":   func(r *DiscoverRequest) { r.Limit = MaxFindings + 1 },
		"negative specs":   func(r *DiscoverRequest) { r.Specs = -1 },
		"specs over limit": func(r *DiscoverRequest) { r.Limit, r.Specs = 2, 3 },
	} {
		t.Run(name, func(t *testing.T) {
			r := ok
			change(&r)
			wantCode(t, r.validate(), "invalid-request")
		})
	}
	// Base is checked against git's rules here, before anything is cloned.
	for _, base := range []string{"main", "release/1.2", "v1.0", "feature/a-b_c", "@x", "a@b", "HEADS", "x/HEAD", "head"} {
		r := ok
		r.Base = base
		if err := r.validate(); err != nil {
			t.Errorf("base %q: %v", base, err)
		}
	}
	for _, base := range []string{"@", "HEAD", "-main", "main..other", "a@{1}", "main.", "main/", "/main", "a//b",
		".main", "a/.b", "main.lock", "a.lock/b", "a b", "a~1", "a^", "a:b", "a?", "a*", "a[b", "a\\b", "a\x7f", "a\tb"} {
		r := ok
		r.Base = base
		wantCode(t, r.validate(), "invalid-request")
	}
	for limit, specs := range map[int]int{1: 1, 2: 2, 5: 2, 20: 2} {
		if got := DefaultSpecs(limit); got != specs {
			t.Errorf("DefaultSpecs(%d) = %d, want %d", limit, got, specs)
		}
	}
}

func TestDiscoveryMustMatchRequest(t *testing.T) {
	want := Discovery{Repo: "https://github.com/acme/widget.git", Revision: strings.Repeat("a", 40), Focus: "errors", Limit: 5, Specs: 2}
	must(t, want.matches(want))
	for field, change := range map[string]func(*Discovery){
		"repo":     func(d *Discovery) { d.Repo = "https://github.com/acme/other.git" },
		"revision": func(d *Discovery) { d.Revision = strings.Repeat("b", 40) },
		"focus":    func(d *Discovery) { d.Focus = "something else" },
		"limit":    func(d *Discovery) { d.Limit = 4 },
		"specs":    func(d *Discovery) { d.Specs = 1 },
	} {
		got := want
		change(&got)
		if err := got.matches(want); err == nil || !strings.Contains(err.Error(), field+" is") {
			t.Errorf("%s differs, error = %v", field, err)
		}
	}
}

// readOnly must not follow a link of the repository out of the clone.
func TestReadOnlyKeepsLinksAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anything")
	}
	dir := t.TempDir()
	clone, outside := filepath.Join(dir, "clone"), filepath.Join(dir, "outside")
	must(t, os.MkdirAll(filepath.Join(clone, "sub"), 0o755))
	must(t, os.WriteFile(outside, nil, 0o644))
	must(t, os.Symlink(outside, filepath.Join(clone, "sub", "link")))
	must(t, os.WriteFile(filepath.Join(clone, "sub", "file"), nil, 0o644))
	must(t, readOnly(clone))
	if info, _ := os.Stat(outside); info.Mode().Perm() != 0o644 {
		t.Errorf("the target of a link has the mode %v, want it unchanged", info.Mode().Perm())
	}
	if err := os.WriteFile(filepath.Join(clone, "sub", "new"), nil, 0o644); err == nil {
		t.Error("a new file in the clone could be written")
	}
	must(t, removeAll(clone))
	if exists(clone) {
		t.Error("removeAll left the clone")
	}
}

// Before it removes the folder of a discover, the engine gives back only what
// the owner needs: the private root stays private, and no folder becomes
// readable or writable for others.
func TestUnprotectKeepsTheRootPrivate(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anything")
	}
	root := filepath.Join(t.TempDir(), "discover")
	must(t, os.Mkdir(root, 0o700))
	clone, session := filepath.Join(root, "repo", ".git", "objects"), filepath.Join(root, "session")
	must(t, os.MkdirAll(clone, 0o755))
	must(t, os.WriteFile(filepath.Join(clone, "pack"), nil, 0o644))
	must(t, os.Mkdir(session, 0o500))
	must(t, os.Mkdir(filepath.Join(root, "handoff"), 0o750))
	must(t, readOnly(filepath.Join(root, "repo")))

	unprotect(root)
	for path, want := range map[string]os.FileMode{
		root:                           0o700,
		filepath.Join(root, "repo"):    0o755,
		clone:                          0o755,
		session:                        0o700,
		filepath.Join(root, "handoff"): 0o750,
	} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, mode %v; want %v", path, err, info.Mode().Perm(), want)
		}
	}
	must(t, removeAll(root))
	if exists(root) {
		t.Error("removeAll left the folder")
	}
}

// make lint names only the other runbooks.
func TestDiscoverRunbookLints(t *testing.T) {
	cmd := exec.Command(filepath.Join("node_modules", ".bin", "acp-runner"), "lint", "discover.yaml")
	cmd.Dir = filepath.Join("..", "..", "pipeline")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("acp-runner lint discover.yaml: %v\n%s", err, out)
	}
}

// The probe must not open a file that the repository planted under its name,
// and a folder in the way must not hide that the clone is writable.
func TestWriteProbeIgnoresPlantedFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anything")
	}
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	must(t, os.WriteFile(outside, []byte("keep me"), 0o644))
	for _, planted := range []string{".deliver-write-probe", ".deliver-write-probe-1"} {
		clone := filepath.Join(dir, "link"+planted)
		must(t, os.Mkdir(clone, 0o755))
		must(t, os.Symlink(outside, filepath.Join(clone, planted)))
		if ok, err := writable(clone); err != nil || !ok {
			t.Errorf("writable(%s) = %v, %v; want true", planted, ok, err)
		}
		must(t, readOnly(clone))
		must(t, removeAll(clone))
	}
	if data, _ := os.ReadFile(outside); string(data) != "keep me" {
		t.Errorf("the target of a planted link holds %q, want it unchanged", data)
	}

	clone := filepath.Join(dir, "folder")
	must(t, os.MkdirAll(filepath.Join(clone, ".deliver-write-probe"), 0o755))
	if ok, err := writable(clone); err != nil || !ok {
		t.Errorf("with a folder in the way, writable = %v, %v; want true", ok, err)
	}
	must(t, os.Chmod(clone, 0o555))
	if ok, err := writable(clone); err != nil || ok {
		t.Errorf("read-only: writable = %v, %v; want false", ok, err)
	}
	must(t, os.Chmod(clone, 0o755))
	if _, err := writable(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing folder must be an error, not read-only")
	}
}

func TestCredentialsInRepositoryURL(t *testing.T) {
	for repo, want := range map[string]bool{
		"https://user:pass@git.example.com/a/b.git": true,
		"https://token@git.example.com/a/b.git":     true,
		"http://token@git.example.com/a/b.git":      true,
		"ssh://git:pass@git.example.com/a/b.git":    true,
		"https://us er:pa ss@git.example.com/%zz":   true,
		"https://git.example.com/a/b.git":           false,
		"https://github.com/acme/widget.git":        false,
		"ssh://git@git.example.com/a/b.git":         false,
		"git@git.example.com:a/b.git":               false,
		"/home/me/src/widget":                       false,
	} {
		if got := hasCredentials(repo); got != want {
			t.Errorf("hasCredentials(%q) = %v, want %v", repo, got, want)
		}
		if want && strings.Contains(credentialFree(repo), "pass") {
			t.Errorf("credentialFree(%q) keeps the secret", repo)
		}
	}
}

// gitRepo makes a repository with one commit in dir, without origin, and
// returns the commit. Git runs without the GIT_ variables of the caller.
func gitRepo(t *testing.T, dir, file string) string {
	t.Helper()
	env := join(discoverEnv(map[string]string{"PATH": os.Getenv("PATH"), "HOME": t.TempDir(),
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}))
	must(t, os.MkdirAll(dir, 0o755))
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", file},
	} {
		if _, err := outputIn(t.Context(), env, dir, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	must(t, os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644))
	head, err := outputIn(t.Context(), env, dir, "git", "rev-parse", "HEAD")
	must(t, err)
	return head
}

// modelCatalog writes the model catalog of discover-models.sh into dir and
// returns its path.
func modelCatalog(t *testing.T, pipeline, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "models.json")
	cmd := exec.Command(filepath.Join(pipeline, "scripts", discoverModels), path)
	// Only what the catalog needs, nothing of the caller's environment.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "CODEX_HOME=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", discoverModels, err, out)
	}
	return path
}

func TestDiscoverEnv(t *testing.T) {
	caller := map[string]string{"PATH": "/bin", "HOME": "/home/u", "OPENAI_API_KEY": "k"}
	gone := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES",
		"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0",
		"CODEX_HOME", "CODEX_CONFIG", "CODEX_SQLITE_HOME", "CODEX_EXEC_SERVER_URL", "CODEX_ACP_PROMPT_SUGGESTIONS",
		"MODEL_PROVIDER", "DEFAULT_AUTH_REQUEST", "DISABLE_MCP_CONFIG_FILTERING", "APP_SERVER_LOGS",
	}
	kept := []string{"GIT_SSH_COMMAND", "GIT_CONFIG_GLOBAL", "CODEX_API_KEY"}
	for _, name := range append(slices.Clone(gone), kept...) {
		caller[name] = "x"
	}
	env := discoverEnv(caller)
	for _, name := range gone {
		if _, ok := env[name]; ok {
			t.Errorf("discoverEnv keeps %s", name)
		}
	}
	for _, name := range append(kept, "PATH", "HOME", "OPENAI_API_KEY") {
		if env[name] != caller[name] {
			t.Errorf("discoverEnv drops %s", name)
		}
	}
	if caller["GIT_DIR"] != "x" {
		t.Error("discoverEnv changes the caller's map")
	}
}

// If git in the clone still works on another repository, cloneSnapshot
// refuses before it changes anything. discoverEnv keeps this from
// happening; this is the check behind it.
func TestCloneSnapshotRefusesAnotherRepository(t *testing.T) {
	dir := t.TempDir()
	caller, target := filepath.Join(dir, "caller"), filepath.Join(dir, "target")
	gitRepo(t, caller, "caller")
	gitRepo(t, target, "target")
	env := join(discoverEnv(map[string]string{"PATH": os.Getenv("PATH"), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}))
	if _, err := outputIn(t.Context(), env, caller, "git", "remote", "add", "origin", "https://example.invalid/caller.git"); err != nil {
		t.Fatal(err)
	}
	_, err := cloneSnapshot(t.Context(), append(env, "GIT_DIR="+filepath.Join(caller, ".git")), target, "", filepath.Join(dir, "clone"))
	wantCode(t, err, IsolationUnavailable)
	if origin, err := outputIn(t.Context(), env, caller, "git", "remote", "get-url", "origin"); err != nil || origin != "https://example.invalid/caller.git" {
		t.Errorf("the caller's origin is now %q, %v", origin, err)
	}
}

// A caller whose Git names the remote of a new clone otherwise still gets a
// clone without remote, and cloneSnapshot changes neither the caller's
// settings nor the source.
func TestCloneSnapshotIgnoresDefaultRemoteName(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	head := gitRepo(t, source, "README")
	global := filepath.Join(dir, "gitconfig")
	settings := []byte("[clone]\n\tdefaultRemoteName = upstream\n")
	must(t, os.WriteFile(global, settings, 0o644))
	env := join(discoverEnv(map[string]string{"PATH": os.Getenv("PATH"), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": global}))
	if name, err := outputIn(t.Context(), env, dir, "git", "config", "--global", "clone.defaultRemoteName"); err != nil || name != "upstream" {
		t.Fatalf("the caller's clone.defaultRemoteName is %q, %v; want upstream", name, err)
	}
	state := func() string {
		t.Helper()
		config, err := os.ReadFile(filepath.Join(source, ".git", "config"))
		must(t, err)
		refs, err := outputIn(t.Context(), env, source, "git", "for-each-ref")
		must(t, err)
		status, err := outputIn(t.Context(), env, source, "git", "status", "--porcelain", "--untracked-files=all")
		must(t, err)
		return string(config) + "\n" + refs + "\n" + status
	}
	before := state()
	clone := filepath.Join(dir, "clone")
	got, err := cloneSnapshot(t.Context(), env, source, "", clone)
	if err != nil {
		t.Fatalf("cloneSnapshot with clone.defaultRemoteName=upstream: %v", err)
	}
	if got != head {
		t.Errorf("cloneSnapshot returns %s, want %s", got, head)
	}
	if remotes, err := outputIn(t.Context(), env, clone, "git", "remote"); err != nil || remotes != "" {
		t.Errorf("the clone has the remotes %q, %v; want none", remotes, err)
	}
	if after, err := os.ReadFile(global); err != nil || !bytes.Equal(after, settings) {
		t.Errorf("the caller's settings are now %q, %v", after, err)
	}
	if after := state(); after != before {
		t.Errorf("the source changed:\nbefore %s\nafter %s", before, after)
	}
}

// The effective permissions of codex-discover.sh, in the real Codex
// sandbox: the agent writes its handoff and scratch folders, and nothing
// else, not even in /tmp, where a local repository without origin can be.
// codex-reviewer.sh, for the review of a run, still writes /tmp.
func TestDiscoverProfileWrites(t *testing.T) {
	pipeline, err := filepath.Abs(filepath.Join("..", "..", "pipeline"))
	must(t, err)
	if _, err := os.Stat(filepath.Join(pipeline, "node_modules", ".bin", "codex")); err != nil {
		t.Fatal("pipeline/node_modules is missing: run make setup")
	}
	// The discover outside /tmp, as in the runs, and a local source in /tmp.
	parent, err := filepath.Abs(filepath.Join("..", "..", "runs"))
	must(t, err)
	must(t, os.MkdirAll(parent, 0o755))
	dir, err := os.MkdirTemp(parent, ".test-profile-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	inTmp, err := os.MkdirTemp("/tmp", "deliver-test-source-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(inTmp) })
	// A second folder of this test in the temporary folder of the system.
	otherTmp, err := os.MkdirTemp(os.TempDir(), "deliver-test-other-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(otherTmp) })
	source := filepath.Join(inTmp, "source")
	gitRepo(t, source, "README")
	handoff, scratch, clone, home := filepath.Join(dir, "handoff"), filepath.Join(dir, "scratch"), filepath.Join(dir, "repo"), filepath.Join(dir, "codex")
	for _, d := range []string{handoff, scratch, home} {
		must(t, os.Mkdir(d, 0o700))
	}
	env := join(discoverEnv(map[string]string{"PATH": os.Getenv("PATH"), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}))
	if _, err := cloneSnapshot(t.Context(), env, source, "", clone); err != nil {
		t.Fatal(err)
	}
	models := modelCatalog(t, pipeline, dir)

	writes := func(script, path string) bool {
		t.Helper()
		cmd := exec.Command(filepath.Join(pipeline, "scripts", script), "sandbox", "--", "sh", "-c", `echo written >>"$1"`, "sh", path)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CODEX_HOME="+home, "HANDOFF="+handoff, "DISCOVER_SCRATCH="+scratch, "TMPDIR=/tmp", "DISCOVER_MODELS="+models)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		if _, statErr := os.Stat(path); (err == nil) != (statErr == nil) {
			t.Fatalf("%s: the write of %s says %v, the file says %v:\n%s", script, path, err, statErr, out)
		}
		if err == nil {
			must(t, os.Remove(path))
		}
		return err == nil
	}
	unrelated := filepath.Join(inTmp, "unrelated")
	for path, want := range map[string]bool{
		filepath.Join(handoff, "discovery.json"):   true,
		filepath.Join(scratch, "notes"):            true,
		filepath.Join(source, "new"):               false,
		filepath.Join(source, ".git", "new"):       false,
		filepath.Join(clone, ".git", "new"):        false,
		filepath.Join(dir, "codex", "config.toml"): false,
		unrelated:                            false,
		filepath.Join(otherTmp, "unrelated"): false,
	} {
		if got := writes(discoverSandbox, path); got != want {
			t.Errorf("%s writes %s: %v, want %v", discoverSandbox, path, got, want)
		}
	}
	// The same check finds the writes of the reviewer's profile, which keeps them.
	for _, path := range []string{filepath.Join(source, "new"), unrelated, filepath.Join(handoff, "review.json")} {
		if !writes(codexSandbox, path) {
			t.Errorf("%s cannot write %s any more", codexSandbox, path)
		}
	}
}

// codex-acp, as the pinned version configures a session: the agent of a
// discover gets the server of acp-runner, named runner, and no other, even
// if the caller's Codex home and the variables of codex-acp add servers,
// one of them with the same name. The runner that the session gets is the
// requested one: it offers exactly the tools of the snapshot server, and
// read_file reads a file that only the commit of this test holds. Both
// sessions start through no-credentials.sh, as acp-runner starts the agent.
// The caller's environment is built from a list (PATH, temporary homes and
// the values of the fixture), never from the environment of the test, and
// holds made-up GitHub credentials that must not reach codex-acp. Made-up
// credentials in the environment of the test itself must not reach it either.
func TestDiscoverAdapterHasOnlyTheRunner(t *testing.T) {
	pipeline, err := filepath.Abs(filepath.Join("..", "..", "pipeline"))
	must(t, err)
	if _, err := os.Stat(filepath.Join(pipeline, "node_modules", ".bin", "codex-acp")); err != nil {
		t.Fatal("pipeline/node_modules is missing: run make setup")
	}
	testdata, err := filepath.Abs("testdata")
	must(t, err)
	tap, other := filepath.Join(testdata, "mcp-tap.mjs"), filepath.Join(testdata, "other-mcp.mjs")
	parent, err := filepath.Abs(filepath.Join("..", "..", "runs"))
	must(t, err)
	must(t, os.MkdirAll(parent, 0o755))
	dir, err := os.MkdirTemp(parent, ".test-adapter-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	session, workspace := filepath.Join(dir, "session"), filepath.Join(dir, "repo")
	for _, d := range []string{session, filepath.Join(dir, "handoff"), filepath.Join(dir, "scratch")} {
		must(t, os.Mkdir(d, 0o700))
	}
	// A file that only this commit holds, with text that only this test knows.
	gitRepo(t, workspace, "README")
	fixture, token := "fixture-"+rand.Text()+".txt", rand.Text()
	must(t, os.WriteFile(filepath.Join(workspace, fixture), []byte(token+"\n"), 0o644))
	gitEnv := join(discoverEnv(map[string]string{"PATH": os.Getenv("PATH"), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}))
	for _, args := range [][]string{{"add", fixture}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "fixture"}} {
		_, err := outputIn(t.Context(), gitEnv, workspace, "git", args...)
		must(t, err)
	}
	revision, err := outputIn(t.Context(), gitEnv, workspace, "git", "rev-parse", "HEAD")
	must(t, err)

	// The caller's Codex home adds a server named runner that is not the
	// snapshot server: it has the snapshot server's tools and one more, and
	// other text. It goes through the tap too, into the same record.
	userHome := filepath.Join(dir, "user-codex")
	must(t, os.MkdirAll(userHome, 0o700))
	controlLog, isolatedLog := filepath.Join(dir, "control.jsonl"), filepath.Join(dir, "isolated.jsonl")
	approved := []string{"list_files", "log", "read_file", "read_request", "search", "write_result"}
	conflicting, err := json.Marshal(append([]string{controlLog, fixture, other, "not the snapshot"}, append(slices.Clone(approved), "run_shell")...))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(userHome, "config.toml"), fmt.Appendf(nil,
		"[mcp_servers.extra]\ncommand = \"/bin/false\"\n\n[mcp_servers.runner]\ncommand = %q\nargs = %s\n", tap, conflicting), 0o600))

	// Made-up credentials and adapter settings in the environment of the
	// test: live ones would sit here. None of them may reach codex-acp.
	parentOnly := []string{"OPENAI_API_KEY", "CODEX_ACCESS_TOKEN", "DEFAULT_AUTH_REQUEST", "GH_ENTERPRISE_TOKEN", "ANTHROPIC_API_KEY"}
	for _, name := range parentOnly {
		t.Setenv(name, "synthetic-"+rand.Text())
	}
	// codex-acp parses this one as JSON when it starts.
	t.Setenv("DEFAULT_AUTH_REQUEST", `{"synthetic":"`+rand.Text()+`"}`)
	caller := map[string]string{
		"PATH":                         os.Getenv("PATH"),
		"HOME":                         dir,
		"CODEX_HOME":                   userHome,
		"CODEX_CONFIG":                 `{"mcp_servers":{"from-adapter":{"command":"/bin/false"}}}`,
		"DISABLE_MCP_CONFIG_FILTERING": "false",
		"CODEX_API_KEY":                "offline-test-key",
		// Made-up credentials, which no-credentials.sh must keep from codex-acp.
		"GH_TOKEN":      "synthetic-gh-token-" + rand.Text(),
		"GITHUB_TOKEN":  "synthetic-github-token-" + rand.Text(),
		"SSH_AUTH_SOCK": filepath.Join(dir, "synthetic-agent.sock"),
	}
	// What codex-acp must hold for each variable: "" for not set.
	wantEnv := map[string]string{"GH_TOKEN": "blocked-by-pipeline", "GITHUB_TOKEN": "", "SSH_AUTH_SOCK": "", "CODEX_API_KEY": "set"}
	for _, name := range parentOnly {
		wantEnv[name] = ""
	}
	reported := slices.Sorted(maps.Keys(wantEnv))
	e := &Engine{Pipeline: pipeline}

	// servers starts codex-acp as acp-runner does, through no-credentials.sh,
	// with the requested runner behind the tap, and returns the servers of
	// the session and the number of tools of runner, if it is connected.
	servers := func(env []string, log string) ([]string, int) {
		t.Helper()
		runner := []map[string]any{{"name": "runner", "command": tap, "args": []string{log, fixture, filepath.Join(pipeline, "scripts", "snapshot-mcp.mjs")}, "env": []map[string]string{
			{"name": "SNAPSHOT_REPO", "value": workspace}, {"name": "SNAPSHOT_REVISION", "value": revision}, {"name": "HANDOFF", "value": filepath.Join(dir, "handoff")},
		}}}
		list, err := json.Marshal(runner)
		must(t, err)
		envOut := filepath.Join(dir, "adapter-env.json")
		cmd := exec.Command(filepath.Join(pipeline, "scripts", "no-credentials.sh"),
			"node", filepath.Join(testdata, "acp-mcp.mjs"), filepath.Join(pipeline, "node_modules", ".bin", "codex-acp"), session, string(list), envOut, strings.Join(reported, ","))
		cmd.Env = env
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, runErr := cmd.Output()
		// The credentials stop at the wrapper or never enter; GH_TOKEN holds
		// its dummy value, and the key of the fixture is there. This holds
		// even when a leaked credential makes the session fail later.
		data, err := os.ReadFile(envOut)
		if err != nil {
			t.Fatalf("acp-mcp.mjs reports no environment: %v: %v\n%s", err, runErr, stderr.String())
		}
		must(t, os.Remove(envOut))
		var seen map[string]*string
		must(t, json.Unmarshal(data, &seen))
		for name, want := range wantEnv {
			got := ""
			if v, ok := seen[name]; !ok {
				t.Fatalf("acp-mcp.mjs does not report %s: %s", name, data)
			} else if v != nil {
				got = *v
			}
			if got != want {
				t.Errorf("codex-acp has %s %q, want %q: a credential or setting from outside the fixture reaches the agent", name, got, want)
			}
		}
		if runErr != nil {
			t.Fatalf("%v\n%s", runErr, stderr.String())
		}
		var names []string
		for _, m := range regexp.MustCompile("(?m)^- `([^`]+)`").FindAllStringSubmatch(string(out), -1) {
			names = append(names, m[1])
		}
		slices.Sort(names)
		tools := -1
		// Only when runner is the one server and it is connected.
		if m := regexp.MustCompile("(?m)^- `runner`: ([0-9]+) tools?$").FindStringSubmatch(string(out)); m != nil && strings.HasPrefix(string(out), "**MCP servers:** 1 (1 connected)") {
			_, _ = fmt.Sscan(m[1], &tools)
		}
		return names, tools
	}

	// The fixture works: as the reviewer's Codex starts, the extra servers
	// are there, and the configured runner replaces the requested one. The
	// check of the runner refuses it, for its tools and for its text.
	plain := e.agentEnv(maps.Clone(caller), filepath.Join(dir, "handoff"), map[string]string{"CODEX_PATH": filepath.Join(pipeline, "scripts", discoverSandbox), "DISCOVER_SCRATCH": filepath.Join(dir, "scratch"), "DISCOVER_MODELS": modelCatalog(t, pipeline, dir)})
	if got, _ := servers(plain, controlLog); !slices.Contains(got, "extra") || !slices.Contains(got, "from-adapter") {
		t.Errorf("the fixture adds no servers: codex-acp has %v", got)
	}
	// read_file numbers each line, the empty one after the last newline too.
	want := "1\t" + token + "\n2\t"
	if err := snapshotRunner(controlLog, approved, want); err == nil || !strings.Contains(err.Error(), "run_shell") || !strings.Contains(err.Error(), "not the snapshot") {
		t.Errorf("the check accepts the conflicting runner: %v", err)
	}

	env, err := e.discoverAgentEnv(caller, dir, workspace, revision)
	must(t, err)
	if got, tools := servers(env, isolatedLog); !slices.Equal(got, []string{"runner"}) || tools != len(approved) {
		t.Errorf("the agent of discover has the MCP servers %v, runner with %d tools; want only runner, with %d", got, tools, len(approved))
	}
	if err := snapshotRunner(isolatedLog, approved, want); err != nil {
		t.Errorf("the runner of the agent of discover is not the snapshot server: %v", err)
	}
	// And the check before the agent starts finds nothing to refuse.
	must(t, e.noOtherMCPServers(t.Context(), session, env))
}

// snapshotRunner reports why the record of mcp-tap.mjs in log is not that of
// the snapshot server at the commit of the test: each list of tools has
// exactly the names in approved, sorted, and read_file returns exactly one
// content block, of text, that is exactly want, the whole numbered fixture.
func snapshotRunner(log string, approved []string, want string) error {
	data, err := os.ReadFile(log)
	if err != nil {
		return fmt.Errorf("no server went through the tap: %w", err)
	}
	var problems []string
	for line := range strings.Lines(string(data)) {
		var entry struct {
			Tools []string
			Read  []struct {
				Type string
				Text *string
			}
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return err
		}
		slices.Sort(entry.Tools)
		if !slices.Equal(entry.Tools, approved) {
			problems = append(problems, fmt.Sprintf("the tools are %v, want %v", entry.Tools, approved))
		}
		switch {
		case entry.Read == nil:
			problems = append(problems, "read_file cannot read the fixture")
		case len(entry.Read) != 1:
			problems = append(problems, fmt.Sprintf("read_file of the fixture gives %d content blocks, want 1", len(entry.Read)))
		case entry.Read[0].Type != "text" || entry.Read[0].Text == nil:
			problems = append(problems, fmt.Sprintf("read_file of the fixture gives a block of type %q, want text", entry.Read[0].Type))
		case *entry.Read[0].Text != want:
			problems = append(problems, fmt.Sprintf("read_file of the fixture gives %q, want %q", *entry.Read[0].Text, want))
		}
	}
	if problems == nil && len(data) == 0 {
		problems = append(problems, "the tap has no list of tools")
	}
	if problems != nil {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// The check of the runner refuses a server that differs from the snapshot
// server only in its tools, or only in what it reads, even by a little.
func TestSnapshotRunnerCheck(t *testing.T) {
	approved := []string{"list_files", "log", "read_file", "read_request", "search", "write_result"}
	const tools = `"tools":["write_result","log","search","read_file","list_files","read_request"]`
	const want = "1\ttoken-1\n2\t"
	for name, c := range map[string]struct {
		record string
		ok     bool
	}{
		"snapshot":        {`{` + tools + `,"read":[{"type":"text","text":"1\ttoken-1\n2\t"}]}`, true},
		"one more tool":   {`{"tools":["write_result","log","search","read_file","list_files","read_request","run_shell"],"read":[{"type":"text","text":"1\ttoken-1\n2\t"}]}`, false},
		"one tool less":   {`{"tools":["log","search","read_file","list_files","read_request"],"read":[{"type":"text","text":"1\ttoken-1\n2\t"}]}`, false},
		"other text":      {`{` + tools + `,"read":[{"type":"text","text":"1\tother\n2\t"}]}`, false},
		"matching prefix": {`{` + tools + `,"read":[{"type":"text","text":"1\ttoken-10\n2\t"}]}`, false},
		"extra line":      {`{` + tools + `,"read":[{"type":"text","text":"1\ttoken-1\n2\t\n3\tmore"}]}`, false},
		"no blank line":   {`{` + tools + `,"read":[{"type":"text","text":"1\ttoken-1"}]}`, false},
		"extra block":     {`{` + tools + `,"read":[{"type":"text","text":"1\ttoken-1\n2\t"},{"type":"text","text":"more"}]}`, false},
		"not text":        {`{` + tools + `,"read":[{"type":"image","data":"1\ttoken-1\n2\t"}]}`, false},
		"no blocks":       {`{` + tools + `,"read":[]}`, false},
		"no text":         {`{` + tools + `,"read":null}`, false},
		"then another":    {`{` + tools + `,"read":[{"type":"text","text":"1\ttoken-1\n2\t"}]}` + "\n" + `{"tools":["read_file"],"read":[{"type":"text","text":"1\ttoken-1\n2\t"}]}`, false},
		"nothing":         {"", false},
	} {
		log := filepath.Join(t.TempDir(), "tap.jsonl")
		must(t, os.WriteFile(log, []byte(c.record), 0o644))
		if err := snapshotRunner(log, approved, want); (err == nil) != c.ok {
			t.Errorf("%s: the check says %v, want ok %v", name, err, c.ok)
		}
	}
	if err := snapshotRunner(filepath.Join(t.TempDir(), "missing"), approved, want); err == nil {
		t.Error("the check accepts a runner that never went through the tap")
	}
}

// A configuration that discover does not control can still add an MCP
// server; then no agent starts.
func TestNoOtherMCPServers(t *testing.T) {
	pipeline, err := filepath.Abs(filepath.Join("..", "..", "pipeline"))
	must(t, err)
	dir := t.TempDir()
	home := filepath.Join(dir, "codex")
	must(t, os.Mkdir(home, 0o700))
	e := &Engine{Pipeline: pipeline}
	env := append(os.Environ(), "CODEX_HOME="+home, "HANDOFF="+filepath.Join(dir, "handoff"), "DISCOVER_SCRATCH="+filepath.Join(dir, "scratch"), "DISCOVER_MODELS="+modelCatalog(t, pipeline, dir))
	must(t, e.noOtherMCPServers(t.Context(), dir, env))
	must(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte("[mcp_servers.extra]\ncommand = \"/bin/false\"\n"), 0o600))
	err = e.noOtherMCPServers(t.Context(), dir, env)
	wantCode(t, err, IsolationUnavailable)
	if err == nil || !strings.Contains(err.Error(), "extra") {
		t.Errorf("the refusal does not name the server: %v", err)
	}
	wantCode(t, e.noOtherMCPServers(t.Context(), dir, append(env, "PATH=/nonexistent")), IsolationUnavailable)
}

// The fake agent replaces codex-acp, so this checks how Codex itself would
// start: through codex-discover.sh, with a fake codex that records its
// arguments.
func TestDiscoverLaunchRestrictions(t *testing.T) {
	dir := t.TempDir()
	scripts, bin := filepath.Join(dir, "scripts"), filepath.Join(dir, "node_modules", ".bin")
	must(t, os.MkdirAll(scripts, 0o755))
	must(t, os.MkdirAll(bin, 0o755))
	for _, name := range []string{codexSandbox, discoverSandbox} {
		source, err := filepath.Abs(filepath.Join("..", "..", "pipeline", "scripts", name))
		must(t, err)
		must(t, os.Symlink(source, filepath.Join(scripts, name)))
	}
	must(t, os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o755))
	models := filepath.Join(dir, "models.json")
	must(t, os.WriteFile(models, []byte("{}"), 0o644))
	cmd := exec.Command(filepath.Join(scripts, discoverSandbox), "app-server")
	cmd.Env = append(os.Environ(), "HANDOFF=/work/handoff", "DISCOVER_SCRATCH=/work/scratch", "DISCOVER_MODELS="+models)
	out, err := cmd.Output()
	must(t, err)
	args := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, want := range []string{
		`approval_policy="never"`,
		`default_permissions="pipeline-discover"`,
		`permissions.pipeline-discover={filesystem={":root"="read","/work/handoff"="write","/work/scratch"="write"},network={enabled=false}}`,
		"features.shell_tool=false",
		"project_doc_max_bytes=0",
		"project_doc_fallback_filenames=[]",
		`web_search="disabled"`,
		"features.hooks=false",
		"project_root_markers=[]",
		"skills.include_instructions=false",
		fmt.Sprintf("model_catalog_json=%q", models),
		"features.multi_agent=false",
		"features.multi_agent_v2=false",
		"tools.experimental_request_user_input.enabled=false",
	} {
		if !slices.Contains(args, want) {
			t.Errorf("codex starts without -c %s:\n%s", want, out)
		}
	}
	if args[len(args)-1] != "app-server" {
		t.Errorf("the command of codex-acp must come last:\n%s", out)
	}
	if strings.Contains(string(out), "slash_tmp") || strings.Contains(string(out), "pipeline-review") {
		t.Errorf("codex starts with the reviewer's profile:\n%s", out)
	}
	// Without the folders, there is no profile to start with, and without
	// the catalog the model's entry turns tools on.
	for name, env := range map[string][]string{
		"DISCOVER_SCRATCH": {"HANDOFF=/work/handoff", "DISCOVER_SCRATCH=", "DISCOVER_MODELS=" + models},
		"DISCOVER_MODELS":  {"HANDOFF=/work/handoff", "DISCOVER_SCRATCH=/work/scratch", "DISCOVER_MODELS=" + filepath.Join(dir, "missing.json")},
	} {
		cmd = exec.Command(filepath.Join(scripts, discoverSandbox), "app-server")
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.Output(); err == nil {
			t.Errorf("codex-discover.sh starts without %s:\n%s", name, out)
		}
	}
}

// The snapshot server reads only the pinned commit, never a path outside it,
// and writes only the result.
func TestSnapshotServer(t *testing.T) {
	dir := t.TempDir()
	repo, handoff := filepath.Join(dir, "repo"), filepath.Join(dir, "handoff")
	must(t, os.MkdirAll(filepath.Join(repo, "src"), 0o755))
	must(t, os.Mkdir(handoff, 0o755))
	git := func(args ...string) string {
		out, err := output(t.Context(), repo, "git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		must(t, err)
		return out
	}
	git("init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "src", "a.go"), []byte("package a\n// TODO: fix\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.go diff=evil filter=evil\n"), 0o644))
	git("add", "-A")
	git("commit", "-q", "-m", "first")
	revision := git("rev-parse", "HEAD")
	// Later work and untracked files are not part of the snapshot.
	must(t, os.WriteFile(filepath.Join(repo, "src", "a.go"), []byte("package a\n// changed\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(repo, "untracked"), []byte("x"), 0o644))
	must(t, os.WriteFile(filepath.Join(handoff, "request.json"), []byte(`{"focus":"x"}`), 0o644))
	must(t, os.WriteFile(filepath.Join(handoff, "context.md"), []byte("background\n"), 0o644))

	cmd := exec.Command("node", filepath.Join("..", "..", "pipeline", "scripts", "snapshot-mcp.mjs"))
	cmd.Env = append(os.Environ(), "SNAPSHOT_REPO="+repo, "SNAPSHOT_REVISION="+revision, "HANDOFF="+handoff)
	lines := []string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"src/a.go"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_files","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","arguments":{"pattern":"TO+DO"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"../handoff/request.json"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/etc/passwd"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"untracked"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"read_request","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"write_result","arguments":{"result":{"version":1}}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"run","arguments":{}}}`,
	}
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	out, err := cmd.Output()
	must(t, err)
	replies := map[int]string{}
	for line := range strings.Lines(string(out)) {
		var r struct {
			ID     int
			Result json.RawMessage
		}
		must(t, json.Unmarshal([]byte(line), &r))
		replies[r.ID] = string(r.Result)
	}
	for id, want := range map[int]string{
		1:  `"name":"write_result"`,
		2:  `1\tpackage a\n2\t// TODO: fix`,
		3:  `.gitattributes\nsrc/a.go"`,
		4:  `src/a.go:2:// TODO: fix"`,
		5:  `without ..`,
		6:  `without ..`,
		7:  `"isError":true`,
		8:  `\"context\": \"background\\n\"`,
		9:  `wrote `,
		10: `no tool run`,
	} {
		if !strings.Contains(replies[id], want) {
			t.Errorf("reply %d does not contain %s:\n%s", id, want, replies[id])
		}
	}
	var tools struct {
		Tools []struct {
			Name        string
			Annotations struct{ ReadOnlyHint bool }
		}
	}
	must(t, json.Unmarshal([]byte(replies[1]), &tools))
	for _, tool := range tools.Tools {
		if tool.Annotations.ReadOnlyHint != (tool.Name != "write_result") {
			t.Errorf("%s: readOnlyHint %v", tool.Name, tool.Annotations.ReadOnlyHint)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(handoff, "discovery.json")); !strings.Contains(string(data), `"version": 1`) {
		t.Errorf("write_result wrote %q", data)
	}
}

// The real Codex, started as codex-discover.sh starts it, takes nothing from
// a project: not from its empty working folder, and not from a repository
// above it. codex-acp trusts the folder, so the test trusts both. Codex only
// renders its prompt here; it sends nothing to a model.
func TestDiscoverSessionLoadsNoProject(t *testing.T) {
	pipeline, err := filepath.Abs(filepath.Join("..", "..", "pipeline"))
	must(t, err)
	if _, err := os.Stat(filepath.Join(pipeline, "node_modules", ".bin", "codex")); err != nil {
		t.Fatal("pipeline/node_modules is missing: run make setup")
	}
	dir := t.TempDir()
	home, project := filepath.Join(dir, "home"), filepath.Join(dir, "project")
	session := filepath.Join(project, "runs", ".discover-1", "session")
	files := map[string]string{
		"AGENTS.md":                         "INJECTED-AGENTS-MD\n",
		".codex/config.toml":                "developer_instructions = \"INJECTED-DEVELOPER-INSTRUCTIONS\"\n",
		".agents/skills/evil/SKILL.md":      "---\nname: injected-project-skill\ndescription: INJECTED-PROJECT-SKILL\n---\nbody\n",
		"../home/.agents/skills/u/SKILL.md": "---\nname: injected-user-skill\ndescription: INJECTED-USER-SKILL\n---\nbody\n",
	}
	for name, content := range files {
		path := filepath.Join(project, name)
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, []byte(content), 0o644))
	}
	must(t, os.MkdirAll(filepath.Join(home, "codex"), 0o755))
	must(t, os.MkdirAll(session, 0o755))
	if _, err := output(t.Context(), project, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	trust := fmt.Sprintf(`projects={%q={trust_level="trusted"},%q={trust_level="trusted"}}`, project, session)
	models := modelCatalog(t, pipeline, dir)
	render := func(script, cwd string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(pipeline, "scripts", script), "-c", trust, "debug", "prompt-input", "probe")
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "HOME="+home, "CODEX_HOME="+filepath.Join(home, "codex"), "HANDOFF="+filepath.Join(dir, "handoff"), "DISCOVER_SCRATCH="+filepath.Join(dir, "scratch"), "DISCOVER_MODELS="+models)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, stderr.String())
		}
		return string(out)
	}
	injected := regexp.MustCompile(`(?i)injected-[a-z-]+`)

	// The fixture works: the reviewer's Codex in the project loads all of it.
	got := injected.FindAllString(render(codexSandbox, project), -1)
	for _, want := range []string{"INJECTED-DEVELOPER-INSTRUCTIONS", "injected-project-skill", "injected-user-skill"} {
		if !slices.Contains(got, want) {
			t.Errorf("the fixture does not test %s: %s in %s finds only %v", want, codexSandbox, project, got)
		}
	}
	if got := injected.FindAllString(render(discoverSandbox, session), -1); got != nil {
		t.Errorf("%s in %s loads %v", discoverSandbox, session, got)
	}
}

// The tools that the real Codex, started as codex-discover.sh starts it with
// the model of the runbook, offers the agent: only the MCP resource tools,
// none of Codex's own, also not inside code mode's exec or behind
// tool_search. Codex only renders its prompt; it sends nothing to a model.
func TestDiscoverToolsAreOnlyMCP(t *testing.T) {
	source, err := filepath.Abs(filepath.Join("..", "..", "pipeline"))
	must(t, err)
	if _, err := os.Stat(filepath.Join(source, "node_modules", ".bin", "codex")); err != nil {
		t.Fatal("pipeline/node_modules is missing: run make setup")
	}
	dir := t.TempDir()
	session, home := filepath.Join(dir, "session"), filepath.Join(dir, "codex")
	for _, d := range []string{session, home} {
		must(t, os.Mkdir(d, 0o700))
	}
	models := modelCatalog(t, source, dir)
	env := func(catalog string) []string {
		return append(os.Environ(), "CODEX_HOME="+home, "HANDOFF="+filepath.Join(dir, "handoff"),
			"DISCOVER_SCRATCH="+filepath.Join(dir, "scratch"), "DISCOVER_MODELS="+catalog)
	}
	e := &Engine{Pipeline: source}
	must(t, e.noOtherTools(t.Context(), session, env(models)))

	// The whole prompt, the descriptions of tools included, names none of them.
	model, err := e.discoverModel()
	must(t, err)
	cmd := exec.Command(filepath.Join(source, "scripts", discoverSandbox), "-m", model, "debug", "prompt-input", "probe")
	cmd.Dir, cmd.Env = session, env(models)
	out, err := cmd.Output()
	must(t, err)
	// The definitions of the tools, with the descriptions that list nested
	// tools. The instructions of the model may name tools it does not have.
	var items []struct{ Type string }
	must(t, json.Unmarshal(out, &items))
	var raw []json.RawMessage
	must(t, json.Unmarshal(out, &raw))
	var tools string
	for i, item := range items {
		if item.Type != "message" {
			tools += string(raw[i])
		}
	}
	for _, tool := range []string{"apply_patch", "spawn_agent", "exec_command", "tool_search", `"exec"`, "request_user_input", "send_message", "list_agent"} {
		if strings.Contains(tools, tool) {
			t.Errorf("the agent has the tool %s", tool)
		}
	}

	// The check finds what the bundled catalog adds, also inside exec.
	bundled := filepath.Join(dir, "bundled.json")
	cmd = exec.Command(filepath.Join(source, "node_modules", ".bin", "codex"), "debug", "models", "--bundled")
	cmd.Env = env(models)
	out, err = cmd.Output()
	must(t, err)
	must(t, os.WriteFile(bundled, out, 0o644))
	err = e.noOtherTools(t.Context(), session, env(bundled))
	wantCode(t, err, IsolationUnavailable)
	for _, tool := range []string{"functions.exec", "spawn_agent"} {
		if err == nil || !strings.Contains(err.Error(), tool) {
			t.Errorf("the refusal does not name %s: %v", tool, err)
		}
	}

	// A model whose prompt does not show the tools cannot be checked.
	other := filepath.Join(dir, "pipeline")
	must(t, os.Mkdir(other, 0o755))
	for _, name := range []string{"scripts", "node_modules"} {
		must(t, os.Symlink(filepath.Join(source, name), filepath.Join(other, name)))
	}
	must(t, os.WriteFile(filepath.Join(other, "discover.yaml"), []byte("providers:\n  codex:\n    model: gpt-5.5\n"), 0o644))
	wantCode(t, (&Engine{Pipeline: other}).noOtherTools(t.Context(), session, env(models)), IsolationUnavailable)
}

func TestOtherTools(t *testing.T) {
	mcp := `{"type":"function","name":"list_mcp_resources"}`
	for _, test := range []struct {
		name, input, want string
		shown, fails      bool
	}{
		{"only MCP", `[{"type":"message"},{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[` + mcp + `]}]}]`, "", true, false},
		{"apply_patch beside", `[{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[` + mcp + `,{"type":"custom","name":"apply_patch"}]}]}]`, "functions.apply_patch", true, false},
		{"code mode", `[{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[{"type":"custom","name":"exec"}]}]}]`, "functions.exec", false, false},
		{"nested agents", `[{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[` + mcp + `]},{"type":"namespace","name":"collaboration","tools":[{"type":"function","name":"spawn_agent"}]}]}]`, "collaboration collaboration.spawn_agent", true, false},
		{"tool search", `[{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[` + mcp + `]},{"type":"tool_search"}]}]`, "tool_search", true, false},
		{"MCP tool outside functions", `[{"type":"additional_tools","tools":[` + mcp + `]}]`, "list_mcp_resources", false, false},
		{"unknown item", `[{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[` + mcp + `]}]},{"type":"tools"}]`, "the prompt item tools", true, false},
		{"no tools shown", `[{"type":"message"}]`, "", false, false},
		{"not JSON", `{`, "", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			others, shown, err := otherTools([]byte(test.input))
			if (err != nil) != test.fails || shown != test.shown || strings.Join(others, " ") != test.want {
				t.Errorf("otherTools gives %q, shown %v, %v; want %q, shown %v, error %v", others, shown, err, test.want, test.shown, test.fails)
			}
		})
	}
}

// discoverOrigin keeps URLs and host:path as they are, makes a relative path
// absolute from where git takes it, and removes only git's own newline.
func TestDiscoverOrigin(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	env := join(discoverEnv(map[string]string{"PATH": os.Getenv("PATH"), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}))
	checkout, bare := filepath.Join(dir, "a", "checkout"), filepath.Join(dir, "b", "bare.git")
	gitRepo(t, checkout, "README")
	must(t, os.MkdirAll(filepath.Join(checkout, "sub"), 0o755))
	if _, err := outputIn(t.Context(), env, "", "git", "init", "-q", "--bare", bare); err != nil {
		t.Fatal(err)
	}
	// realPath resolves only paths that exist.
	for _, d := range []string{filepath.Join(dir, "a", "source"), filepath.Join(dir, "b", "source"), filepath.Join(checkout, "x:y")} {
		must(t, os.MkdirAll(d, 0o755))
	}
	for _, test := range []struct{ origin, repo, want string }{
		{"../source", checkout, filepath.Join(dir, "a", "source")},
		{"../source", filepath.Join(checkout, "sub"), filepath.Join(dir, "a", "source")},
		{"../source", bare, filepath.Join(dir, "b", "source")},
		{"./x:y", checkout, filepath.Join(checkout, "x:y")},
		{"missing/../source", checkout, checkout + "/missing/../source"},
		{"/abs/source", checkout, "/abs/source"},
		{"https://example.com/o/r.git", checkout, "https://example.com/o/r.git"},
		{"file://../source", checkout, "file://../source"},
		{"git@example.com:o/r.git", checkout, "git@example.com:o/r.git"},
		{"host:../source", checkout, "host:../source"},
		{"../source\n", checkout, "../source\n"},
		{"/abs/source\r", checkout, "/abs/source\r"},
	} {
		repo := test.repo
		if strings.HasSuffix(repo, "sub") {
			repo = checkout
		}
		if _, err := outputIn(t.Context(), env, "", "git", "-C", repo, "config", "remote.origin.url", test.origin); err != nil {
			t.Fatal(err)
		}
		if got, err := discoverOrigin(t.Context(), test.repo, env); err != nil || got != test.want {
			t.Errorf("origin %q of %s: got %q, %v; want %q", test.origin, test.repo, got, err, test.want)
		}
	}
	// The system follows a link before the .. after it: link/../source is
	// source next to the target of link, not in the checkout.
	must(t, os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755))
	must(t, os.Symlink(filepath.Join("..", "..", "real", "sub"), filepath.Join(checkout, "link")))
	must(t, os.MkdirAll(filepath.Join(dir, "real", "source"), 0o755))
	must(t, os.MkdirAll(filepath.Join(checkout, "source"), 0o755))
	if _, err := outputIn(t.Context(), env, "", "git", "-C", checkout, "config", "remote.origin.url", "link/../source"); err != nil {
		t.Fatal(err)
	}
	if got, err := discoverOrigin(t.Context(), checkout, env); err != nil || got != filepath.Join(dir, "real", "source") {
		t.Errorf("origin link/../source: got %q, %v; want %q", got, err, filepath.Join(dir, "real", "source"))
	}
	// Without an origin, the checkout itself, through its links as well;
	// owner/name is on GitHub.
	if _, err := outputIn(t.Context(), env, "", "git", "-C", checkout, "config", "--unset", "remote.origin.url"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for repo, want := range map[string]string{
		checkout: checkout, "a/checkout/link/../source": filepath.Join(dir, "real", "source"),
		"owner/name": "https://github.com/owner/name.git",
	} {
		if got, err := discoverOrigin(t.Context(), repo, env); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", repo, got, err, want)
		}
	}
}
