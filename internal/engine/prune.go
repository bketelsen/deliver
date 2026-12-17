package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Pruned says that the workspace of a run is gone, so nothing can continue it.
type Pruned struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"` // merged, closed or age
}

// PruneReport is what Prune did with each run that still had a workspace.
type PruneReport struct {
	DryRun     bool        `json:"dry_run"`
	FreedBytes int64       `json:"freed_bytes"` // in a dry run: what a real one would free
	Removed    []PrunedRun `json:"removed"`
	Kept       []PrunedRun `json:"kept"`
}

// PrunedRun is one line of the report. The reason is merged, closed or age for
// a removed workspace, and running, pr-open, recent or failed for a kept one.
type PrunedRun struct {
	ID      string `json:"id"`
	Reason  string `json:"reason"`
	PR      string `json:"pr,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	Message string `json:"message,omitempty"`
}

var ageLimit = regexp.MustCompile(`^([1-9][0-9]{0,4})([mhd])$`)

// Prune removes the workspaces of runs that nobody needs to continue: at once
// when the pull request is merged or closed, and after olderThan without any
// work when there is no pull request. It never touches a running run or one
// with an open pull request. The rest of the run folder stays, because Start
// finds a run with the same key there.
//
// A run that it cannot check or remove does not stop the others. Prune then
// returns both the report and an error.
func (e *Engine) Prune(olderThan string, dryRun bool) (*PruneReport, error) {
	m := ageLimit.FindStringSubmatch(olderThan)
	if m == nil {
		return nil, refuse("invalid-request", "age %q needs a number up to 99999 with m, h or d, for example 7d", olderThan)
	}
	n, _ := strconv.Atoi(m[1])
	age := time.Duration(n) * map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]

	entries, err := os.ReadDir(e.Runs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	report := &PruneReport{DryRun: dryRun, Removed: []PrunedRun{}, Kept: []PrunedRun{}}
	failed := 0
	for _, entry := range entries {
		r, err := e.find(entry.Name())
		if err != nil || !exists(r.repo()) {
			continue
		}
		line, remove, err := r.prune(age, dryRun)
		if err != nil {
			line.Reason, line.Message, remove = "failed", err.Error(), false
			failed++
		}
		if remove {
			report.Removed = append(report.Removed, line)
			report.FreedBytes += line.Bytes
		} else {
			report.Kept = append(report.Kept, line)
		}
	}
	if failed > 0 {
		return report, refuse("prune-incomplete", "%d run(s) could not be checked or removed; see the reason failed in kept", failed)
	}
	return report, nil
}

func (r run) prune(age time.Duration, dryRun bool) (line PrunedRun, remove bool, err error) {
	line.ID = r.id
	s, err := r.status()
	if err != nil {
		return line, false, err
	}
	line.PR = s.PR
	seen := r.lastWork(s)
	switch {
	case s.Pruned != nil: // the last removal did not finish
		line.Reason = s.Pruned.Reason
	case s.State == Running:
		line.Reason = "running"
		return line, false, nil
	case s.PR != "":
		state, err := pullRequestState(s.PR)
		if err != nil {
			return line, false, err
		}
		if state == "OPEN" {
			line.Reason = "pr-open"
			return line, false, nil
		}
		line.Reason = strings.ToLower(state)
	case time.Since(seen) < age:
		line.Reason = "recent"
		return line, false, nil
	default:
		line.Reason = "age"
	}
	line.Bytes = size(r.repo())
	if dryRun {
		return line, true, nil
	}

	// GitHub was asked without the lock. So look again whether the run went on.
	lock, err := r.lock()
	if busy := (*Error)(nil); errors.As(err, &busy) {
		line.Reason, line.Bytes = "running", 0
		return line, false, nil
	} else if err != nil {
		return line, false, err
	}
	defer lock.Close()
	if s, err = r.statusWhen(false); err != nil {
		return line, false, err
	}
	if !r.lastWork(s).Equal(seen) {
		line.Reason, line.Bytes = "recent", 0
		return line, false, nil
	}
	// The mark comes first: a run with half a workspace must not continue.
	if s.Pruned == nil {
		mark := Pruned{At: time.Now().UTC().Truncate(time.Second), Reason: line.Reason}
		if err := writeJSON(r.path("pruned.json"), mark); err != nil {
			return line, false, err
		}
	}
	return line, true, removeTree(r.repo())
}

// lastWork is the time when something last worked on a run that does not run.
// A supervisor that died left no end, but its log has a time.
func (r run) lastWork(s *Status) time.Time {
	if s.FinishedAt != nil {
		return *s.FinishedAt
	}
	if info, err := os.Stat(r.attemptPath(s.Attempt, "log")); err == nil {
		return info.ModTime()
	}
	return s.StartedAt
}

// pullRequestState returns OPEN, CLOSED or MERGED.
func pullRequestState(pr string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	data, err := output(ctx, "", "gh", "pr", "view", pr, "--json", "state")
	if err != nil {
		return "", err
	}
	var now struct{ State string }
	if err := json.Unmarshal([]byte(data), &now); err != nil {
		return "", err
	}
	switch now.State {
	case "OPEN", "CLOSED", "MERGED":
		return now.State, nil
	}
	return "", fmt.Errorf("%s has the unknown state %q", pr, now.State)
}

func size(dir string) (total int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// removeTree also removes folders without write permission, such as a Go module
// cache that a check put into the workspace.
func removeTree(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() && err == nil {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}
