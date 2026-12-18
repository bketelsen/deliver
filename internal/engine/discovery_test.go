package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readDiscoveryExample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "discovery", name))
	must(t, err)
	return data
}

// Every example in testdata/discovery is valid, and it comes out of Go as the
// same JSON that went in.
func TestDiscoveryExamplesRoundTrip(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("testdata", "discovery", "*.json"))
	must(t, err)
	if len(names) == 0 {
		t.Fatal("no examples in testdata/discovery")
	}
	for _, path := range names {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data := readDiscoveryExample(t, filepath.Base(path))
			d, err := ParseDiscovery(data)
			if err != nil {
				t.Fatal(err)
			}
			out, err := json.Marshal(d)
			must(t, err)
			var want, got any
			must(t, json.Unmarshal(data, &want))
			must(t, json.Unmarshal(out, &got))
			if !reflect.DeepEqual(got, want) {
				t.Errorf("round trip changed the result:\n got %s\nwant %s", out, data)
			}
			again, err := ParseDiscovery(out)
			if err != nil {
				t.Fatalf("the written result is not valid: %v", err)
			}
			if !reflect.DeepEqual(again, d) {
				t.Errorf("second read differs:\n got %+v\nwant %+v", again, d)
			}
		})
	}
}

// An empty success and a failure both may have no findings. Only the status
// tells them apart, and a failure always says why.
func TestDiscoveryEmptySuccessIsNotFailure(t *testing.T) {
	for _, c := range []struct {
		name     string
		status   string
		failed   bool
		findings int
	}{
		{"empty.json", DiscoveryComplete, false, 0},
		{"complete.json", DiscoveryComplete, false, 3},
		{"incomplete-empty.json", DiscoveryIncomplete, true, 0},
		{"incomplete.json", DiscoveryIncomplete, true, 1},
	} {
		d, err := ParseDiscovery(readDiscoveryExample(t, c.name))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if d.Status != c.status || (d.Failure != "") != c.failed || len(d.Findings) != c.findings {
			t.Errorf("%s: status %q, failure %q, %d findings; want status %q, failure %v, %d findings",
				c.name, d.Status, d.Failure, len(d.Findings), c.status, c.failed, c.findings)
		}
	}

	// A complete result with a failure, or an incomplete one without, is
	// neither.
	for _, c := range []struct{ example, status, failure, want string }{
		{"empty.json", DiscoveryComplete, "out of time", "failure must be empty"},
		{"incomplete-empty.json", DiscoveryIncomplete, "", "failure must say why"},
		{"incomplete-empty.json", DiscoveryIncomplete, "  ", "failure must say why"},
		{"empty.json", "", "", "status must be"},
		{"empty.json", "failed", "out of time", "status must be"},
	} {
		d, err := ParseDiscovery(readDiscoveryExample(t, c.example))
		must(t, err)
		d.Status, d.Failure = c.status, c.failure
		if err := d.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("status %q, failure %q: got %v, want an error with %q", c.status, c.failure, err, c.want)
		}
	}
}

// Each change to a valid example makes it invalid, and the error names the
// problem.
func TestDiscoveryRejects(t *testing.T) {
	spec := func() map[string]any {
		return map[string]any{"title": "fix: x", "description": "x", "acceptance": []any{"x"}, "out_of_scope": []any{}}
	}
	finding := func(key string) map[string]any {
		return map[string]any{"key": key, "title": "t", "evidence": []any{"e"}, "rationale": "r", "spec": spec()}
	}
	findings := func(d map[string]any) []any { return d["findings"].([]any) }
	first := func(d map[string]any) map[string]any { return findings(d)[0].(map[string]any) }

	for name, c := range map[string]struct {
		change func(d map[string]any)
		want   string
	}{
		// Malformed results.
		"unknown version":            {func(d map[string]any) { d["version"] = 2 }, "version must be 1"},
		"no version":                 {func(d map[string]any) { delete(d, "version") }, "version must be 1"},
		"no repo":                    {func(d map[string]any) { delete(d, "repo") }, "repo must be"},
		"repo of two lines":          {func(d map[string]any) { d["repo"] = "a/b\nc/d" }, "repo must be"},
		"short revision":             {func(d map[string]any) { d["revision"] = "0123456" }, "revision must be"},
		"uppercase revision":         {func(d map[string]any) { d["revision"] = strings.Repeat("A", 40) }, "revision must be"},
		"branch as revision":         {func(d map[string]any) { d["revision"] = "main" }, "revision must be"},
		"no focus":                   {func(d map[string]any) { d["focus"] = " " }, "focus must be"},
		"unknown status":             {func(d map[string]any) { d["status"] = "done" }, "status must be"},
		"unknown field":              {func(d map[string]any) { d["score"] = 3 }, `unknown field "score"`},
		"unknown field in a finding": {func(d map[string]any) { first(d)["severity"] = "high" }, `unknown field "severity"`},
		"unknown field in a spec":    {func(d map[string]any) { first(d)["spec"].(map[string]any)["owner"] = "x" }, `unknown field "owner"`},
		"findings missing":           {func(d map[string]any) { delete(d, "findings") }, "findings is required"},
		"findings null":              {func(d map[string]any) { d["findings"] = nil }, "findings is required"},
		"findings not a list":        {func(d map[string]any) { d["findings"] = "none" }, "cannot unmarshal"},
		"key not a slug":             {func(d map[string]any) { first(d)["key"] = "Server Errors" }, "key must be"},
		"no key":                     {func(d map[string]any) { delete(first(d), "key") }, "key must be"},
		"key too long":               {func(d map[string]any) { first(d)["key"] = strings.Repeat("a", 65) }, "key must be"},
		"no title":                   {func(d map[string]any) { first(d)["title"] = "" }, "title must be"},
		"no evidence":                {func(d map[string]any) { first(d)["evidence"] = []any{} }, "evidence must list"},
		"empty evidence":             {func(d map[string]any) { first(d)["evidence"] = []any{"a", " "} }, "evidence must list"},
		"no rationale":               {func(d map[string]any) { delete(first(d), "rationale") }, "rationale must not"},

		// Duplicate identifiers.
		"duplicate key": {func(d map[string]any) {
			findings(d)[2].(map[string]any)["key"] = first(d)["key"]
		}, "finding 3 (server-ignores-write-errors): key is the same as that of finding 1"},

		// Missing or incomplete specs for the top findings.
		"top finding without spec": {func(d map[string]any) { delete(first(d), "spec") }, "finding 1 (server-ignores-write-errors): spec is required"},
		"second finding without spec": {func(d map[string]any) {
			delete(findings(d)[1].(map[string]any), "spec")
		}, "finding 2 (timeout-not-configurable): spec is required"},
		"null spec":               {func(d map[string]any) { first(d)["spec"] = nil }, `field "spec" must not be null`},
		"spec without title":      {func(d map[string]any) { delete(first(d)["spec"].(map[string]any), "title") }, "invalid spec: title"},
		"spec without acceptance": {func(d map[string]any) { first(d)["spec"].(map[string]any)["acceptance"] = []any{} }, "invalid spec: acceptance"},
		"spec without description": {func(d map[string]any) {
			first(d)["spec"].(map[string]any)["description"] = ""
		}, "invalid spec: description"},
		"invalid spec below the top": {func(d map[string]any) {
			s := spec()
			delete(s, "acceptance")
			findings(d)[2].(map[string]any)["spec"] = s
		}, "finding 3 (panic-recovery-missing): invalid spec"},
		"more specs than the limit": {func(d map[string]any) { d["specs"] = 4 }, "specs must be"},
		"negative specs":            {func(d map[string]any) { d["specs"] = -1 }, "specs must be"},

		// Too many findings.
		"more findings than the limit": {func(d map[string]any) {
			d["findings"] = append(findings(d), finding("one-more"))
		}, "findings has 4 entries, more than the limit of 3"},
		"limit above the maximum": {func(d map[string]any) {
			d["limit"] = MaxFindings + 1
			var many []any
			for i := range MaxFindings + 1 {
				many = append(many, finding("f-"+strings.Repeat("x", i+1)))
			}
			d["findings"] = many
		}, "limit must be from 1 to 20"},
		"limit zero": {func(d map[string]any) { d["limit"], d["specs"] = 0, 0 }, "limit must be from 1"},
	} {
		t.Run(name, func(t *testing.T) {
			var d map[string]any
			must(t, json.Unmarshal(readDiscoveryExample(t, "complete.json"), &d))
			c.change(d)
			data, err := json.Marshal(d)
			must(t, err)
			_, err = ParseDiscovery(data)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want an error with %q", err, c.want)
			}
		})
	}

	for name, data := range map[string]string{
		"empty input":     "",
		"not JSON":        "findings: none",
		"cut off":         `{"version": 1, "repo": "example/widgets"`,
		"an array":        "[]",
		"two objects":     string(readDiscoveryExample(t, "empty.json")) + "{}",
		"trailing tokens": string(readDiscoveryExample(t, "empty.json")) + "]",
	} {
		if _, err := ParseDiscovery([]byte(data)); err == nil || !strings.Contains(err.Error(), "invalid discovery result") {
			t.Errorf("%s: got %v, want an invalid discovery result", name, err)
		}
	}
}

// The number of findings with a spec is specs, or all findings if there are
// fewer.
func TestDiscoverySpecsUpToAvailable(t *testing.T) {
	d, err := ParseDiscovery(readDiscoveryExample(t, "incomplete.json"))
	must(t, err)
	if d.Specs <= len(d.Findings) {
		t.Fatalf("the example must ask for more specs than it has findings: specs %d, %d findings", d.Specs, len(d.Findings))
	}
	d.Findings[0].Spec = nil
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "spec is required") {
		t.Errorf("got %v, want spec is required", err)
	}

	d, err = ParseDiscovery(readDiscoveryExample(t, "complete.json"))
	must(t, err)
	d.Specs = 0
	for i := range d.Findings {
		d.Findings[i].Spec = nil
	}
	if err := d.Validate(); err != nil {
		t.Errorf("with specs 0, no finding needs a spec: %v", err)
	}
}

// A missing or null specs decodes to 0, which would drop every required spec.
// Only an explicit 0 means that no finding needs one.
func TestDiscoverySpecsMustBePresent(t *testing.T) {
	for name, c := range map[string]struct {
		change func(d map[string]any)
		want   string
	}{
		"specs missing": {func(d map[string]any) { delete(d, "specs") }, `field "specs" is required`},
		"specs null":    {func(d map[string]any) { d["specs"] = nil }, `field "specs" must not be null`},
		"specs zero":    {func(d map[string]any) { d["specs"] = 0 }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var d map[string]any
			must(t, json.Unmarshal(readDiscoveryExample(t, "complete.json"), &d))
			c.change(d)
			for _, f := range d["findings"].([]any) {
				delete(f.(map[string]any), "spec")
			}
			data, err := json.Marshal(d)
			must(t, err)
			_, err = ParseDiscovery(data)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("specs 0 needs no spec: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}

// encoding/json decodes null as absent, and writing the result back drops it.
// The format names a string for failure and an object for a finding's spec, so
// a null is refused, even where the field may be absent.
func TestDiscoveryOptionalMembersNotNull(t *testing.T) {
	lower := func(d map[string]any) map[string]any { return d["findings"].([]any)[2].(map[string]any) }
	for name, c := range map[string]struct {
		example string
		change  func(d map[string]any)
		want    string
	}{
		"failure null when complete":      {"complete.json", func(d map[string]any) { d["failure"] = nil }, `field "failure" must not be null`},
		"failure null when incomplete":    {"incomplete.json", func(d map[string]any) { d["failure"] = nil }, `field "failure" must not be null`},
		"optional spec null":              {"complete.json", func(d map[string]any) { lower(d)["spec"] = nil }, `field "spec" must not be null`},
		"failure absent when complete":    {"complete.json", func(d map[string]any) { delete(d, "failure") }, ""},
		"failure empty when complete":     {"complete.json", func(d map[string]any) { d["failure"] = "" }, ""},
		"failure text when incomplete":    {"incomplete.json", func(d map[string]any) { d["failure"] = "out of time" }, ""},
		"optional spec absent":            {"complete.json", func(d map[string]any) { delete(lower(d), "spec") }, ""},
		"optional spec present and valid": {"complete.json", func(d map[string]any) { lower(d)["spec"] = d["findings"].([]any)[0].(map[string]any)["spec"] }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var d map[string]any
			must(t, json.Unmarshal(readDiscoveryExample(t, c.example), &d))
			c.change(d)
			data, err := json.Marshal(d)
			must(t, err)
			_, err = ParseDiscovery(data)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("want no error, got %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}

// encoding/json matches names in any case and keeps the last of two equal
// names. A reader in another language may read the same text otherwise, so
// the result refuses both, in the result, a finding and a spec.
func TestDiscoveryExactUniqueNames(t *testing.T) {
	base := string(readDiscoveryExample(t, "complete.json"))
	replace := func(old, repl string) string {
		t.Helper()
		if strings.Count(base, old) < 1 {
			t.Fatalf("complete.json has no %q", old)
		}
		return strings.Replace(base, old, repl, 1)
	}
	for name, c := range map[string]struct{ data, want string }{
		"specs in another case after specs": {replace(`"specs": 2,`, `"specs": 2, "SPECS": 0,`), `unknown field "SPECS"`},
		"specs only in another case":        {replace(`"specs": 2,`, `"Specs": 2,`), `unknown field "Specs"`},
		"specs twice":                       {replace(`"specs": 2,`, `"specs": 2, "specs": 0,`), `field "specs" appears more than once`},
		"status twice":                      {replace(`"status": "complete",`, `"status": "complete", "status": "complete",`), `field "status" appears more than once`},
		"key in another case":               {replace(`"key": `, `"KEY": `), `unknown field "KEY"`},
		"key twice in a finding":            {replace(`"key": `, `"key": "other", "key": `), `field "key" appears more than once`},
		"spec in another case":              {replace(`"spec": {`, `"Spec": {`), `unknown field "Spec"`},
		"title in another case in a spec":   {replace(`"spec": {`, `"spec": {"TITLE": "x", `), `unknown field "TITLE"`},
		"title twice in a spec":             {replace(`"spec": {`, `"spec": {"title": "x", `), `field "title" appears more than once`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseDiscovery([]byte(c.data))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}
