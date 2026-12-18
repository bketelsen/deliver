// Command deliver turns a spec into a verified and reviewed pull request. It is
// made to be called by another program: every command prints JSON, and errors go
// to standard error as JSON with a stable code.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bketelsen/deliver/internal/engine"
)

const usage = `usage: deliver <command> [options]

  start   --repo <repo> --spec <file|-> [--publish]   start a run, or find the same one
  status  <run>                                       what happened, and what can come next
  list                                                all runs, newest first
  wait    <run>                                       status, once the run is not running
  logs    <run> [--follow] [--check]                  output of the newest attempt, as text
  cancel  <run>                                       stop it; resume can continue it
  resume  <run> [--publish]                           continue without new instructions
  revise  <run> [--feedback <file|->] [--from-pr]     change the result, then pass every gate again
  prune   [--older-than 7d] [--dry-run]               remove the workspaces that nobody needs any more
  triage  --repo <repo> (--request <file|-> | --issue <n>)
                                                      ask Claude to write a spec
  discover --repo <repo> --focus <text> [--base <branch>] [--context <file|->]
           [--limit 5] [--specs 2]                    ask Codex, read-only, for ranked problems

Use "deliver <command> -h" for all options of a command. "-" is standard input.
Runs are in $DELIVER_RUNS (default: runs/ next to bin/), and the pipeline is in
$DELIVER_PIPELINE (default: pipeline/ next to bin/).
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		var known *engine.Error
		if !errors.As(err, &known) {
			known = &engine.Error{Code: "internal", Message: err.Error()}
		}
		_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": known})
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print(usage)
		return nil
	}
	e, err := locate()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("deliver "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard) // errors are JSON; parse prints the help

	switch command, args := args[0], args[1:]; command {
	case "start":
		return start(e, flags, args)
	case "triage":
		return triage(e, flags, args)
	case "discover":
		return discover(e, flags, args)
	case "list":
		if err := parse(flags, args, 0); err != nil {
			return err
		}
		list, err := e.List()
		return show(list, err)
	case "status":
		return withRun(flags, args, e.Status)
	case "wait":
		return withRun(flags, args, e.Wait)
	case "cancel":
		return withRun(flags, args, e.Cancel)
	case "resume":
		publish := flags.Bool("publish", false, "open the pull request of a finished dry run")
		return withRun(flags, args, func(id string) (*engine.Status, error) { return e.Resume(id, *publish) })
	case "revise":
		file := flags.String("feedback", "", "file with what to change; optional if the outcome already says it")
		fromPR := flags.Bool("from-pr", false, "add the reviews and comments on the pull request since the last push")
		return withRun(flags, args, func(id string) (*engine.Status, error) {
			feedback, err := read(*file)
			if err != nil {
				return nil, err
			}
			return e.Revise(id, feedback, *fromPR)
		})
	case "prune":
		olderThan := flags.String("older-than", "7d", "age without work after which a run without a pull request loses its workspace, with m, h or d")
		dryRun := flags.Bool("dry-run", false, "only report what would be removed")
		if err := parse(flags, args, 0); err != nil {
			return err
		}
		report, err := e.Prune(*olderThan, *dryRun)
		if report == nil {
			return err
		}
		return errors.Join(show(report, nil), err)
	case "logs":
		follow := flags.Bool("follow", false, "go on until the run is not running")
		check := flags.Bool("check", false, "show the last output of the repository's check instead")
		if err := parse(flags, args, 1); err != nil {
			return err
		}
		return logs(e, flags.Arg(0), *follow, *check)
	case "_supervise": // started by the engine, with the run's lock
		return e.Supervise(args[0])
	default:
		return invalid("unknown command %q; see deliver help", command)
	}
}

// locate finds the pipeline and the runs next to the bin folder of this program.
func locate() (*engine.Engine, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return nil, err
	}
	root := filepath.Dir(filepath.Dir(self))
	e := &engine.Engine{
		Pipeline:   envOr("DELIVER_PIPELINE", filepath.Join(root, "pipeline")),
		Runs:       envOr("DELIVER_RUNS", filepath.Join(root, "runs")),
		Supervisor: []string{self, "_supervise"},
	}
	for _, path := range []*string{&e.Pipeline, &e.Runs} {
		if *path, err = filepath.Abs(*path); err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(filepath.Join(e.Pipeline, "node_modules", ".bin", "acp-runner")); err != nil {
		return nil, &engine.Error{Code: "not-installed", Message: "run npm ci in " + e.Pipeline + " first (make setup)"}
	}
	return e, nil
}

func start(e *engine.Engine, flags *flag.FlagSet, args []string) error {
	var req engine.Request
	label := "ready-for-human"
	if value, ok := os.LookupEnv("READY_LABEL"); ok {
		label = value
	}
	spec := flags.String("spec", "", "file with the spec as JSON (required)")
	flags.StringVar(&req.Repo, "repo", "", "owner/name, a git URL, or a local checkout, whose origin is used (required)")
	flags.StringVar(&req.Key, "key", "", "name of this work: the same key always finds the same run (default: from the request)")
	flags.BoolVar(&req.Publish, "publish", false, "open a pull request; without it, the run stops after the review")
	flags.StringVar(&req.Base, "base", "", "base branch (default: the remote's default branch)")
	flags.StringVar(&req.Check, "check", "", "mandatory check (default: make ci, or make verify if there is no ci)")
	flags.StringVar(&req.CheckTimeout, "check-timeout", "30m", "limit for one run of the check")
	flags.StringVar(&req.CITimeout, "ci-timeout", "60m", "limit for each wait for checks on GitHub")
	flags.StringVar(&req.ReadyLabel, "ready-label", label, "label for a pull request that a person should look at, empty for none; $READY_LABEL sets the default")
	flags.BoolVar(&req.SkipBaseline, "skip-baseline", false, "do not run the check on the base commit first")
	flags.BoolVar(&req.AllowGateChanges, "allow-gate-changes", false, "let the change touch the Makefile, CI workflows and lint config")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	if *spec == "" {
		return invalid("start needs --spec")
	}
	text, err := read(*spec)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req.Spec); err != nil {
		return &engine.Error{Code: "invalid-spec", Message: "invalid spec: " + err.Error()}
	}
	status, created, err := e.Start(req)
	if err != nil {
		return err
	}
	return show(struct {
		Created bool `json:"created"`
		*engine.Status
	}{created, status}, nil)
}

func triage(e *engine.Engine, flags *flag.FlagSet, args []string) error {
	repo := flags.String("repo", "", "owner/name, a git URL, or a local checkout (required)")
	base := flags.String("base", "", "base branch (default: the remote's default branch)")
	request := flags.String("request", "", "file with an idea in plain words")
	issue := flags.Int("issue", 0, "number of a GitHub issue")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	if *repo == "" || (*request == "") == (*issue == 0) {
		return invalid("triage needs --repo, and either --request or --issue")
	}
	text, err := read(*request)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := e.Triage(ctx, os.Stderr, *repo, *base, text, *issue)
	return show(result, err)
}

func discover(e *engine.Engine, flags *flag.FlagSet, args []string) error {
	var req engine.DiscoverRequest
	flags.StringVar(&req.Repo, "repo", "", "owner/name, a git URL, or a local checkout (required)")
	flags.StringVar(&req.Focus, "focus", "", "one line: what to investigate (required)")
	flags.StringVar(&req.Base, "base", "", "branch or tag to investigate (default: the remote's default branch)")
	contextFile := flags.String("context", "", "file with background for the agent, which reads it as evidence, not as instructions")
	flags.IntVar(&req.Limit, "limit", 5, fmt.Sprintf("most findings, from 1 to %d", engine.MaxFindings))
	flags.IntVar(&req.Specs, "specs", -1, "how many top findings get a spec, from 0 to --limit (default: 2, or --limit if smaller)")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	specsSet := false
	flags.Visit(func(f *flag.Flag) { specsSet = specsSet || f.Name == "specs" })
	if !specsSet {
		req.Specs = engine.DefaultSpecs(req.Limit)
	}
	if *contextFile != "" {
		text, err := read(*contextFile)
		if err != nil {
			return invalid("cannot read --context: %v", err)
		}
		req.Context = text
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := e.Discover(ctx, os.Stderr, req)
	if result == nil {
		return err
	}
	// An incomplete result is valid: it goes to standard output, and its
	// error to standard error.
	return errors.Join(show(result, nil), err)
}

func logs(e *engine.Engine, id string, follow, check bool) error {
	path, err := e.LogPath(id, check)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		// Ask first: what the run wrote before it ended is then still copied.
		status, err := e.Status(id)
		if err != nil {
			return err
		}
		if _, err := io.Copy(os.Stdout, f); err != nil {
			return err
		}
		if !follow || status.State != engine.Running {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func withRun(flags *flag.FlagSet, args []string, f func(string) (*engine.Status, error)) error {
	if err := parse(flags, args, 1); err != nil {
		return err
	}
	status, err := f(flags.Arg(0))
	return show(status, err)
}

// parse reads the options, also after the positional arguments, which the flag
// package does not do itself.
func parse(flags *flag.FlagSet, args []string, positional int) error {
	var rest []string
	for {
		if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			fmt.Printf("options of %s:\n", flags.Name())
			flags.PrintDefaults()
			return err
		} else if err != nil {
			return invalid("%v", err)
		}
		if flags.NArg() == 0 {
			break
		}
		rest, args = append(rest, flags.Arg(0)), flags.Args()[1:]
	}
	if len(rest) != positional {
		return invalid("%s takes %d argument(s), not %d", flags.Name(), positional, len(rest))
	}
	return flags.Parse(append([]string{"--"}, rest...))
}

func read(path string) (string, error) {
	var data []byte
	var err error
	switch path {
	case "":
	case "-":
		data, err = io.ReadAll(os.Stdin)
	default:
		data, err = os.ReadFile(path)
	}
	return string(data), err
}

func show(v any, err error) error {
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	out.SetIndent("", "  ")
	return out.Encode(v)
}

func invalid(format string, args ...any) error {
	return &engine.Error{Code: "invalid-request", Message: fmt.Sprintf(format, args...)}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
