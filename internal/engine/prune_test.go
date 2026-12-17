package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// prune checks the one line of the report, and returns the error code.
func (w *world) prune(olderThan string, dryRun bool, removed, kept string) error {
	w.t.Helper()
	report, err := w.engine.Prune(olderThan, dryRun)
	if report == nil {
		w.t.Fatal(err)
	}
	reason := func(list []PrunedRun) string {
		if len(list) == 0 {
			return ""
		}
		return list[0].Reason
	}
	if got, gotKept := reason(report.Removed), reason(report.Kept); got != removed || gotKept != kept {
		w.t.Fatalf("removed = %q, kept = %q; want %q and %q\n%+v", got, gotKept, removed, kept, report)
	}
	if (removed != "") != (report.FreedBytes > 0) {
		w.t.Errorf("freed %d bytes", report.FreedBytes)
	}
	return err
}

// age moves the end of the last attempt into the past.
func (w *world) age(s *Status, by time.Duration) {
	w.t.Helper()
	path := filepath.Join(s.Dir, "attempts", "1", "result.json")
	var end result
	must(w.t, readJSON(path, &end))
	end.FinishedAt = end.FinishedAt.Add(-by)
	must(w.t, writeJSON(path, end))
}

func TestPrunePullRequest(t *testing.T) {
	w := newWorld(t, "green").onGitHub()
	s := w.deliver()
	w.want(s, ReadyForHuman)
	repo := filepath.Join(s.Dir, "repo")

	// An open pull request can still get a revision, however old it is.
	w.age(s, 1000*time.Hour)
	must(t, w.prune("7d", false, "", "pr-open"))

	// Without an answer from GitHub, nothing goes, and the caller learns it.
	offline := filepath.Join(w.github, "offline")
	must(t, os.WriteFile(offline, nil, 0o644))
	wantCode(t, w.prune("7d", false, "", "failed"), "prune-incomplete")
	must(t, os.Remove(offline))

	must(t, os.WriteFile(filepath.Join(w.github, "merged"), nil, 0o644))
	must(t, w.prune("7d", true, "merged", ""))
	if s, err := w.engine.Status(s.ID); err != nil || s.Pruned != nil || !exists(repo) {
		t.Fatalf("the dry run changed the run: %+v, %v", s, err)
	}
	must(t, w.prune("7d", false, "merged", ""))
	if exists(repo) {
		t.Error("the workspace is still there")
	}

	// The record stays, the same key still finds it, and nothing continues it.
	again, created, err := w.engine.Start(Request{
		Repo: w.repo, Publish: true, CheckTimeout: "1m", CITimeout: "1m", ReadyLabel: "ready-for-human", Spec: w.request().Spec,
	})
	must(t, err)
	if created || again.ID != s.ID || again.PR == "" || again.Pruned == nil || again.Pruned.Reason != "merged" || len(again.Next) != 0 {
		t.Errorf("created = %v, status = %+v", created, again)
	}
	_, err = w.engine.Revise(s.ID, "more", false)
	wantCode(t, err, "not-allowed")
	must(t, w.prune("7d", false, "", "")) // nothing left to do

	// A removal that stopped in the middle is finished the next time.
	must(t, os.MkdirAll(repo, 0o755))
	must(t, os.WriteFile(filepath.Join(repo, "rest"), []byte("x"), 0o644))
	must(t, w.prune("7d", false, "merged", ""))
}

func TestPruneByAge(t *testing.T) {
	w := newWorld(t, "happy")
	s := w.deliver(func(r *Request) { r.Publish = false })
	w.want(s, Verified)
	must(t, w.prune("7d", false, "", "recent"))

	// A check can leave folders that nobody may write to.
	cache := filepath.Join(s.Dir, "repo", "cache")
	must(t, os.MkdirAll(cache, 0o755))
	must(t, os.WriteFile(filepath.Join(cache, "file"), []byte("x"), 0o444))
	must(t, os.Chmod(cache, 0o555))
	w.age(s, 8*24*time.Hour)
	must(t, w.prune("7d", false, "age", ""))
	if exists(filepath.Join(s.Dir, "repo")) {
		t.Error("the workspace is still there")
	}
	_, err := w.engine.Resume(s.ID, true)
	wantCode(t, err, "not-allowed")
}

func TestPruneLeavesRunningRunsAlone(t *testing.T) {
	w := newWorld(t, "happy")
	s, release := w.startHeld()
	must(t, w.prune("1m", false, "", "running"))
	release()
	s = w.wait(s.ID)
	w.want(s, Pushed)
	for _, age := range []string{"", "7", "0d", "-1d", "7w", "999999d"} {
		_, err := w.engine.Prune(age, false)
		wantCode(t, err, "invalid-request")
	}
}
