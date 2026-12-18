package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Feedback goes to an agent that can run commands, and anybody can comment on a
// public repository. So read only people with a role in the repository.
var trusted = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

// pullRequestFeedback collects the reviews and comments that trusted people
// wrote on the pull request since the last push.
func (r run) pullRequestFeedback() (string, error) {
	pr := r.gate("pr-url")
	if pr == "" {
		return "", refuse("no-pr", "run %s has no pull request", r.id)
	}
	info, err := os.Stat(filepath.Join(r.gates(), "pushed"))
	if err != nil {
		return "", err
	}
	since := info.ModTime()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	api := strings.Replace(strings.TrimPrefix(pr, "https://github.com/"), "/pull/", "/pulls/", 1)
	issue := strings.Replace(api, "/pulls/", "/issues/", 1)

	var parts []string
	for _, path := range []string{api + "/reviews", api + "/comments", issue + "/comments"} {
		data, err := output(ctx, "", "gh", "api", "--paginate", "--slurp", "repos/"+path+"?per_page=100")
		if err != nil {
			return "", err
		}
		var pages [][]struct {
			Body        string
			Path        string
			Line        int
			State       string
			Association string    `json:"author_association"`
			SubmittedAt time.Time `json:"submitted_at"`
			CreatedAt   time.Time `json:"created_at"`
			User        struct{ Login string }
		}
		if err := json.Unmarshal([]byte(data), &pages); err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		for _, page := range pages {
			for _, c := range page {
				at := c.CreatedAt
				if at.IsZero() {
					at = c.SubmittedAt
				}
				if !trusted[c.Association] || at.Before(since) || strings.TrimSpace(c.Body) == "" {
					continue
				}
				where := ""
				if c.Path != "" {
					where = fmt.Sprintf(" on %s:%d", c.Path, c.Line)
				}
				parts = append(parts, fmt.Sprintf("### %s%s\n\n%s", c.User.Login, where, c.Body))
			}
		}
	}
	if parts == nil {
		return "", refuse("no-feedback", "%s has no reviews or comments from people with a role in the repository since the last push", pr)
	}
	return "Reviews and comments on the pull request:\n\n" + strings.Join(parts, "\n\n"), nil
}

// Triage is an agent's answer to an idea or an issue.
type Triage struct {
	Decision string `json:"decision"` // ready, needs-info or reject
	Reason   string `json:"reason"`
	Spec     *Spec  `json:"spec"`
}

// Triage asks an agent to turn a request into a spec. It is here for use
// without an orchestrator, which writes its own specs. It blocks until the
// agent is done, reports progress to log, and leaves no run behind.
func (e *Engine) Triage(ctx context.Context, log io.Writer, repo, base, request string, issue int) (*Triage, error) {
	repo, err := canonicalRepo(repo)
	if err != nil {
		return nil, err
	}
	if issue > 0 {
		name := githubName(repo)
		if name == "" {
			return nil, refuse("invalid-request", "an issue needs a GitHub repository")
		}
		if request, err = output(ctx, "", "gh", "issue", "view", strconv.Itoa(issue), "-R", name,
			"--json", "number,title,body,comments,url", "--jq",
			`"GitHub issue #\(.number): \(.title)\n\(.url)\n\n\(.body)\n" + ([.comments[] | "\n--- comment by \(.author.login)\n\(.body)\n"] | add // "")`,
		); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(e.Runs, 0o755); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(e.Runs, ".triage-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	workspace, handoff := filepath.Join(dir, "repo"), filepath.Join(dir, "handoff")
	if err := os.Mkdir(handoff, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(handoff, "request.md"), []byte(request+"\n"), 0o644); err != nil {
		return nil, err
	}
	if err := cloneRepo(ctx, repo, base, workspace); err != nil {
		return nil, err
	}
	env, err := e.env(ctx, workspace, handoff, map[string]string{"ATTEMPT": dir})
	if err != nil {
		return nil, err
	}
	// Triage keeps no run folder, so its runner is the one of a new attempt.
	runner, err := e.runnerOf(Attempt{Runner: newMark.backend, StateFormat: newMark.stateFormat})
	if err != nil {
		return nil, err
	}
	if end := runner.run(ctx, job{
		runbook: "triage.yaml", workspace: workspace, state: filepath.Join(dir, "state"), env: env, log: log,
	}); end.kind != endDone {
		return nil, refuse(AgentFailed, "triage: %s", end.words)
	}
	var t Triage
	if err := readJSON(filepath.Join(handoff, "triage.json"), &t); err != nil {
		return nil, err
	}
	if t.Spec != nil && issue > 0 {
		t.Spec.Issue = issue
	}
	return &t, nil
}
