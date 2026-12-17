package engine

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"testing"
)

// Callers learn the outcomes from two documents. Both must name every outcome
// of the code, and no other.
func TestDocumentsNameEveryOutcome(t *testing.T) {
	want := slices.Sorted(maps.Keys(outcomes))
	for path, heading := range map[string]string{
		"../../docs/specs/cli.md":                     "| Outcome | Meaning |",
		"../../.agents/skills/drive-deliver/SKILL.md": "| Outcome | Do |",
	} {
		data, err := os.ReadFile(path)
		must(t, err)
		table := regexp.MustCompile(`(?m)^ *` + regexp.QuoteMeta(heading) + `.*\n(?: *\|.*\n)+`).FindString(string(data))
		var got []string
		for _, row := range regexp.MustCompile(`(?m)^ *\|([^|]*)\|`).FindAllStringSubmatch(table, -1) {
			for _, name := range regexp.MustCompile("`([a-z-]+)`").FindAllStringSubmatch(row[1], -1) {
				got = append(got, name[1])
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s names the outcomes\n%v, want\n%v", path, got, want)
		}
	}
}
