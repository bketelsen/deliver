// Package pibridge holds step A of the Pi evaluation (see README.md). The
// scenarios themselves run through run.sh, outside `make ci`; this test, which
// `make ci` runs, checks the traces they recorded.
package pibridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// scenarioNames reads the trace names that pi-bridge.test.mjs records.
func scenarioNames(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("pi-bridge.test.mjs")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`recordTrace\("([a-z0-9-]+)"`),
		regexp.MustCompile(`\["(unsupported-model-[a-z0-9-]+)",`),
	} {
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			seen[m[1]] = true
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatal("found no recordTrace call in pi-bridge.test.mjs")
	}
	return names
}

// TestEveryScenarioHasATrace fails when a scenario has no trace, or a trace has
// no scenario: rerun `test/pi-bridge/run.sh --record`.
func TestEveryScenarioHasATrace(t *testing.T) {
	names := scenarioNames(t)
	want := map[string]bool{}
	for _, n := range names {
		want[n+".json"] = true
		if _, err := os.Stat(filepath.Join("traces", n+".json")); err != nil {
			t.Errorf("scenario %q has no trace; run test/pi-bridge/run.sh --record", n)
		}
	}
	files, err := filepath.Glob(filepath.Join("traces", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !want[filepath.Base(f)] {
			t.Errorf("%s belongs to no scenario; delete it or rerun test/pi-bridge/run.sh --record", f)
		}
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		cited := strings.Contains(string(readme), n+".json") ||
			(strings.HasPrefix(n, "unsupported-model-") && strings.Contains(string(readme), "unsupported-model-*.json"))
		if !cited {
			t.Errorf("README.md cites no evidence for trace %q", n)
		}
	}
}

// Patterns that a sanitized trace must not contain.
var leaks = map[string]*regexp.Regexp{
	// Not after a placeholder or a path segment: <sandbox>/home/ is relative.
	"absolute home or temp path": regexp.MustCompile(`(^|[^>\w.-])/(home|Users|root|tmp|var/folders)/`),
	// Pi names a session folder after its working folder with each separator
	// turned into a hyphen: /tmp/x/repo becomes --tmp-x-repo--.
	"absolute path encoded by Pi": regexp.MustCompile(`--(home|Users|root|tmp|var-folders)-`),
	// mkdtemp names of the harness, whatever TMPDIR holds them.
	"temporary folder name":   regexp.MustCompile(`pi-bridge-[A-Za-z0-9]{6}([^A-Za-z0-9]|$)`),
	"canary credential value": regexp.MustCompile(`canary-[a-z]`),
	"uuid":                    regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`),
	// Colons in ISO times, hyphens in Pi's session file names.
	"timestamp":            regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}[:-]\d{2}`),
	"port":                 regexp.MustCompile(`127\.0\.0\.1:\d`),
	"non-loopback address": regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`),
	"bearer token":         regexp.MustCompile(`(?i)bearer\s+[a-z0-9]`),
}

// A loopback address without a port, as in the connection summaries.
var bareLoopback = regexp.MustCompile(`127\.0\.0\.1([^:\d]|$)`)

// findLeak returns the names of the leak patterns that match text.
func findLeak(text string) []string {
	text = strings.ReplaceAll(text, "127.0.0.1:<port>", "loopback")
	text = bareLoopback.ReplaceAllString(text, "loopback$1")
	var found []string
	for what, re := range leaks {
		if re.MatchString(text) {
			found = append(found, what)
		}
	}
	sort.Strings(found)
	return found
}

// TestLeakPatternsCatchPiSessionNames keeps the check able to see the forms
// that once slipped through: Pi's session folder, which encodes the sandbox
// path with hyphens (also under a custom TMPDIR), and its file name, where an
// underscore follows the time.
func TestLeakPatternsCatchPiSessionNames(t *testing.T) {
	for _, leaked := range []string{
		`home/.pi/agent/sessions/--tmp-pi-bridge-wxtSSf-repo--/2026-12-18T12-45-26-903Z_<uuid>.jsonl`,
		`home/.pi/agent/sessions/--srv-scratch-pi-bridge-Ab12Cd-repo--/<time>_<uuid>.jsonl`,
		`home/.pi/agent/sessions/--<sandbox>-repo--/2026-12-18T12-45-26-903Z_<uuid>.jsonl`,
		`<tmp>/pi-bridge-caller-Xy9Zq1/.pi/agent`,
		`"host": "203.0.113.7"`,
		`"cwd": "/home/someone/repo"`,
		`file:///tmp/pi-bridge-x/repo`,
	} {
		if len(findLeak(leaked)) == 0 {
			t.Errorf("no leak pattern matches %q", leaked)
		}
	}
	for _, clean := range []string{
		`home/.pi/agent/sessions/--<sandbox>-repo--/<time>_<uuid>.jsonl`,
		`"agent": "pi-bridge",`,
		`<caller-home>/.pi/agent`,
		`"host": "127.0.0.1", "port": "<endpoint>"`,
		`HOME=<sandbox>/home/.pi/agent`,
	} {
		if found := findLeak(clean); len(found) != 0 {
			t.Errorf("%q is sanitized, but %v match it", clean, found)
		}
	}
}

// TestTracesAreSanitized checks that each trace is valid JSON, names its
// scenario, and holds nothing of the machine that recorded it.
func TestTracesAreSanitized(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("traces", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no traces; run test/pi-bridge/run.sh --record")
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var trace struct {
			Scenario string `json:"scenario"`
		}
		if err := json.Unmarshal(raw, &trace); err != nil {
			t.Errorf("%s: not JSON: %v", f, err)
			continue
		}
		if trace.Scenario+".json" != filepath.Base(f) {
			t.Errorf("%s: scenario field is %q", f, trace.Scenario)
		}
		text := string(raw)
		for _, what := range findLeak(text) {
			loc := leaks[what].FindStringIndex(text)
			t.Errorf("%s: %s at %q; fix traces.mjs and rerun test/pi-bridge/run.sh --record", f, what, text[loc[0]:min(loc[1]+20, len(text))])
		}
	}
}
