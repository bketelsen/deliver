package bounds

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func fixedClock() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) }

func itoa(n int) string { return strconv.Itoa(n) }

func initT(t *testing.T, s Settings) *Bounds {
	t.Helper()
	b, err := Init(filepath.Join(t.TempDir(), "bounds"), s)
	if err != nil {
		t.Fatal(err)
	}
	b.Now = fixedClock
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func openT(t *testing.T, dir string) *Bounds {
	t.Helper()
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.Now = fixedClock
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// path is the folder's path, for tests that change files by hand.
func (b *Bounds) path() string { return b.root.Name() }

func authorize(t *testing.T, b *Bounds, id, task string, turns, revisions int) {
	t.Helper()
	if _, err := b.Authorize(Authorization{ID: id, Task: task, By: "owner (synthetic)", Limits: Limits{Turns: turns, Revisions: revisions}}); err != nil {
		t.Fatal(err)
	}
}

// snapshot reads every file under dir, to prove that nothing changed.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[rel] = string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			files[rel] = "link to " + target
		default:
			files[rel] = info.Mode().String()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestSettingsAreFinite(t *testing.T) {
	ok := Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1}
	for _, tc := range []struct {
		s    Settings
		want bool
	}{
		{ok, true},
		{Settings{Slots: CapSlots, MaxTurns: CapTurns, MaxRevisions: CapRevisions}, true},
		{Settings{Slots: 0, MaxTurns: 1, MaxRevisions: 1}, false},
		{Settings{Slots: -1, MaxTurns: 1, MaxRevisions: 1}, false},
		{Settings{Slots: CapSlots + 1, MaxTurns: 1, MaxRevisions: 1}, false},
		{Settings{Slots: 1, MaxTurns: 0, MaxRevisions: 1}, false},
		{Settings{Slots: 1, MaxTurns: CapTurns + 1, MaxRevisions: 1}, false},
		{Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 0}, false},
		{Settings{Slots: 1, MaxTurns: 1, MaxRevisions: CapRevisions + 1}, false},
	} {
		b, err := Init(filepath.Join(t.TempDir(), "b"), tc.s)
		if (err == nil) != tc.want {
			t.Errorf("%+v: err %v", tc.s, err)
		}
		if err == nil {
			b.Close()
		}
	}
}

func TestSettingsAreInherited(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bounds")
	s := Settings{Slots: 2, MaxTurns: 5, MaxRevisions: 2}
	if _, err := Open(dir); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("open before init: %v", err)
	}
	if b, err := Init(dir, s); err != nil {
		t.Fatal(err)
	} else {
		b.Close()
	}
	if b, err := Init(dir, s); err != nil {
		t.Fatalf("the same settings again: %v", err)
	} else {
		b.Close()
	}
	if _, err := Init(dir, Settings{Slots: 3, MaxTurns: 5, MaxRevisions: 2}); !errors.Is(err, ErrSettingsMismatch) {
		t.Fatalf("other settings: %v", err)
	}
	if b := openT(t, dir); b.Settings() != s {
		t.Fatalf("open: %+v", b.Settings())
	}
	// No temporary file is left behind: settings.json, settings.ref,
	// settings.sum and slots/ only.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 4 {
		t.Fatalf("folder after Init: %v", entries)
	}
	// A hand-edited settings file cannot make a limit unbounded.
	for _, bad := range []string{`{"slots":0,"max_turns":5,"max_revisions":2}`, `{"slots":2,"max_turns":100000,"max_revisions":2}`,
		`{"slots":2,"max_turns":5,"max_revisions":2,"unbounded":true}`, `{"slots":2,"max_turns":5,"max_revisions":2}{"slots":64}`,
		`{"slots":2,"max_turns":5,"max_revisions":2}`, `{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[7]}`,
		`{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[7,7]}`, `{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[0,7]}`,
		`{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[7,8]}`,
		`{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[7,8],"slot_tokens":["` + strings.Repeat("a", 32) + `"]}`,
		`{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[7,8],"slot_tokens":["` + strings.Repeat("a", 32) + `","` + strings.Repeat("a", 32) + `"]}`,
		`{"slots":2,"max_turns":5,"max_revisions":2,"slot_inodes":[7,8],"slot_tokens":["` + strings.Repeat("a", 32) + `","` + strings.Repeat("A", 32) + `"]}`} {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil {
			t.Errorf("open with %s: want an error", bad)
		}
	}
}

// Processes and goroutines that Init one folder at the same time with
// different settings: exactly one wins, and the file holds what it wrote.
func TestConcurrentInit(t *testing.T) {
	for round := range 50 {
		dir := filepath.Join(t.TempDir(), "bounds")
		var wg sync.WaitGroup
		var mu sync.Mutex
		var won []Settings
		for i := range 8 {
			wg.Go(func() {
				s := Settings{Slots: i + 1, MaxTurns: 1, MaxRevisions: 1}
				b, err := Init(dir, s)
				switch {
				case err == nil:
					mu.Lock()
					won = append(won, s)
					mu.Unlock()
					b.Close()
				case !errors.Is(err, ErrSettingsMismatch):
					t.Errorf("round %d, init %d: %v", round, i, err)
				}
			})
		}
		wg.Wait()
		if len(won) != 1 {
			t.Fatalf("round %d: winners %v, want exactly 1", round, won)
		}
		if b := openT(t, dir); b.Settings() != won[0] {
			t.Fatalf("round %d: the folder holds %+v, the winner wrote %+v", round, b.Settings(), won[0])
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 4 {
			t.Fatalf("round %d: folder %v", round, entries)
		}
		// Only the winner created slot files: a losing Init with more
		// slots left none.
		var got, want []string
		entries, _ := os.ReadDir(filepath.Join(dir, "slots"))
		for _, e := range entries {
			got = append(got, e.Name())
		}
		for n := range won[0].Slots {
			want = append(want, slotName(n), refName(n))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: slots/ holds %v, the winner with %d slots made %v", round, got, won[0].Slots, want)
		}
	}
}

// The package takes nothing from the environment of its process, so a
// process cannot change a limit with a variable it inherited.
func TestNoEnvironment(t *testing.T) {
	src, err := os.ReadFile("bounds.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{"os.Getenv", "os.LookupEnv", "os.Environ", "syscall.Getenv"} {
		if strings.Contains(string(src), call) {
			t.Errorf("bounds.go calls %s", call)
		}
	}
}

func TestSlotsInOneProcess(t *testing.T) {
	b := initT(t, Settings{Slots: 2, MaxTurns: 1, MaxRevisions: 1})
	a, err := b.Admit("a")
	if err != nil {
		t.Fatal(err)
	}
	c, err := b.Admit("c")
	if err != nil {
		t.Fatal(err)
	}
	if a.Number() == c.Number() {
		t.Fatalf("two holders of slot %d", a.Number())
	}
	if _, err := b.Admit("d"); !errors.Is(err, ErrBusy) {
		t.Fatalf("third: %v", err)
	}
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
	d, err := b.Admit("d")
	if err != nil || d.Number() != a.Number() {
		t.Fatalf("after release: %v %v", d, err)
	}
}

// Slot files are bound to what Init created: swapped or replaced files, a
// missing slots folder or a missing file admit nobody, and a release or a
// failed admission never writes a slot file.
func TestSlotFilesAreBoundToInit(t *testing.T) {
	two := Settings{Slots: 2, MaxTurns: 1, MaxRevisions: 1}
	slots := func(b *Bounds, n int) string { return filepath.Join(b.path(), "slots", itoa(n)+".lock") }

	b := initT(t, two)
	if err := os.Rename(slots(b, 0), slots(b, 0)+".x"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(slots(b, 1), slots(b, 0)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(slots(b, 0)+".x", slots(b, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Admit("x"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("swapped: %v", err)
	}

	b = initT(t, two)
	if err := os.Remove(slots(b, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Admit("x"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("missing, with slot 0 free: %v", err)
	}
	if err := os.WriteFile(slots(b, 1), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openT(t, b.path()).Admit("x"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("replaced, after a reopen: %v", err)
	}

	b = initT(t, two)
	if err := os.RemoveAll(filepath.Join(b.path(), "slots")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Admit("x"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("no slots folder: %v", err)
	}

	// A slot file whose token was changed admits nobody.
	b = initT(t, two)
	if err := os.WriteFile(slots(b, 1), []byte(strings.Repeat("0", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Admit("x"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("another token: %v", err)
	}

	// Admit and Release leave the lock files as they are.
	b = initT(t, two)
	before := map[int]string{}
	for n := range 2 {
		data, err := os.ReadFile(slots(b, n))
		if err != nil || len(data) != 33 {
			t.Fatalf("slot %d after Init: %q %v", n, data, err)
		}
		before[n] = string(data)
	}
	s, err := b.Admit("x")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Release(); err != nil {
		t.Fatal(err)
	}
	for n := range 2 {
		if data, _ := os.ReadFile(slots(b, n)); string(data) != before[n] {
			t.Errorf("slot %d: %q", n, data)
		}
	}
}

func TestAuthorizationBoundaries(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	n := 0
	auth := func(task string, turns, revisions int) error {
		n++
		_, err := b.Authorize(Authorization{ID: fmt.Sprintf("auth-%d", n), Task: task, By: "owner (synthetic)", Limits: Limits{Turns: turns, Revisions: revisions}})
		return err
	}
	for _, tc := range []struct {
		task             string
		turns, revisions int
		want             bool
	}{
		{"t", 1, 1, true},
		{"t", 5, 2, true},
		{"t", 0, 1, false},
		{"t", -1, 1, false},
		{"t", 6, 1, false},
		{"t", 1, 0, false},
		{"t", 1, 3, false},
		{"../escape", 1, 1, false},
		{"Upper", 1, 1, false},
		{"", 1, 1, false},
		{"a/b", 1, 1, false},
		{strings.Repeat("a", 64), 1, 1, true},
		{strings.Repeat("a", 65), 1, 1, false},
	} {
		if err := auth(tc.task, tc.turns, tc.revisions); (err == nil) != tc.want {
			t.Errorf("%q %d %d: err %v", tc.task, tc.turns, tc.revisions, err)
		}
	}
	if _, err := b.Authorize(Authorization{ID: "no-person", Task: "t", Limits: Limits{Turns: 1, Revisions: 1}}); err == nil {
		t.Error("an authorization without a person should be refused")
	}
	if _, err := b.Authorize(Authorization{ID: "../x", Task: "t", By: "o", Limits: Limits{Turns: 1, Revisions: 1}}); err == nil {
		t.Error("a bad authorization ID should be refused")
	}
}

func TestSpendBoundaries(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	if _, err := b.Spend("t", Turn); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("without authorization: %v", err)
	}
	if _, err := b.Budget("t"); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("budget without authorization: %v", err)
	}
	authorize(t, b, "a1", "t", 1, 2)
	if got, err := b.Spend("t", Turn); err != nil || got.Used.Turns != 1 {
		t.Fatalf("the last turn: %+v %v", got, err)
	}
	if _, err := b.Spend("t", Turn); !errors.Is(err, ErrExhausted) {
		t.Fatalf("one turn past the limit: %v", err)
	}
	// Kinds are counted apart.
	for i := 1; i <= 2; i++ {
		if got, err := b.Spend("t", Revision); err != nil || got.Used.Revisions != i {
			t.Fatalf("revision %d: %+v %v", i, got, err)
		}
	}
	if _, err := b.Spend("t", Revision); !errors.Is(err, ErrExhausted) {
		t.Fatalf("one revision past the limit: %v", err)
	}
	if _, err := b.Spend("t", Kind("tokens")); err == nil {
		t.Fatal("an unknown kind should be refused")
	}
	got, _ := b.Budget("t")
	if got.Used != (Limits{Turns: 1, Revisions: 2}) {
		t.Fatalf("a rejection must not count: %+v", got)
	}
}

func TestAuthorizationIsSeparatePerTask(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	authorize(t, b, "shared", "one", 1, 1)
	if _, err := b.Authorize(Authorization{ID: "shared", Task: "two", By: "o", Limits: Limits{Turns: 1, Revisions: 1}}); !errors.Is(err, ErrAuthorizationUsed) {
		t.Fatalf("one authorization for two tasks: %v", err)
	}
	if _, err := b.Spend("two", Turn); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("task two: %v", err)
	}
}

// A renewal that fails before its event is in the ledger grants nothing,
// not even after the cause is gone and the folder is opened again.
func TestFailedRenewalGrantsNothing(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	authorize(t, b, "a1", "t", 1, 1)
	if _, err := b.Spend("t", Turn); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(b.path(), "tasks", "t", "ledger.jsonl")
	spent := func(r *Bounds) {
		t.Helper()
		if _, err := r.Spend("t", Turn); !errors.Is(err, ErrExhausted) {
			t.Fatalf("after a failed renewal: %v", err)
		}
		if got, err := r.Budget("t"); err != nil || got.Authorization != "a1" {
			t.Fatalf("budget after a failed renewal: %+v %v", got, err)
		}
	}

	// A symbolic link in place of the ledger: refused while the task's state
	// is checked, before the ID is reserved, so the ID stays free.
	if err := os.Rename(ledger, ledger+".keep"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), ledger); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Authorize(Authorization{ID: "a2", Task: "t", By: "o", Limits: Limits{Turns: 5, Revisions: 2}}); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("renewal through a link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(b.path(), "authorizations", "a2")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failure before the reservation took the ID: %v", err)
	}
	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ledger+".keep", ledger); err != nil {
		t.Fatal(err)
	}
	spent(openT(t, b.path()))

	// A second name for the ledger: the ID is reserved, then the append is
	// refused. The grant is not in the ledger, so it does not count, and the
	// reserved ID stays used. The same ID a2 is free here because the first
	// failure came before the reservation.
	if err := os.Link(ledger, ledger+".second"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Authorize(Authorization{ID: "a2", Task: "t", By: "o", Limits: Limits{Turns: 5, Revisions: 2}}); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("renewal with a hard link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.path(), "authorizations", "a2")); err != nil {
		t.Fatalf("the ID was not taken first: %v", err)
	}
	if err := os.Remove(ledger + ".second"); err != nil {
		t.Fatal(err)
	}
	r := openT(t, b.path())
	spent(r)
	// The failure after the reservation used its ID up; a new one works.
	if _, err := r.Authorize(Authorization{ID: "a2", Task: "t", By: "o", Limits: Limits{Turns: 5, Revisions: 2}}); !errors.Is(err, ErrAuthorizationUsed) {
		t.Fatalf("the ID of a failed renewal: %v", err)
	}
	authorize(t, r, "a3", "t", 1, 1)
	if _, err := r.Spend("t", Turn); err != nil {
		t.Fatalf("after a new authorization: %v", err)
	}
}

// A crash between the ledger and budget.json leaves budget.json one event
// behind. The next call completes it, after a restart too.
func TestCrashBetweenLedgerAndBudget(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	budget := filepath.Join(b.path(), "tasks", "t", "budget.json")
	behind := func(step func()) {
		t.Helper()
		old, err := os.ReadFile(budget)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		step()
		if old == nil {
			err = os.Remove(budget)
		} else {
			err = os.WriteFile(budget, old, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// The first authorization, with no budget.json written.
	behind(func() { authorize(t, b, "a1", "t", 2, 1) })
	r := openT(t, b.path())
	if got, err := r.Budget("t"); err != nil || got.Authorization != "a1" || got.Used != (Limits{}) {
		t.Fatalf("after a crash in the first authorization: %+v %v", got, err)
	}
	// A spend.
	behind(func() {
		if _, err := r.Spend("t", Turn); err != nil {
			t.Fatal(err)
		}
	})
	r = openT(t, b.path())
	if got, err := r.Spend("t", Turn); err != nil || got.Used.Turns != 2 {
		t.Fatalf("after a crash in a spend: %+v %v", got, err)
	}
	if _, err := r.Spend("t", Turn); !errors.Is(err, ErrExhausted) {
		t.Fatalf("the crashed spend was given back: %v", err)
	}
	// A renewal.
	behind(func() { authorize(t, r, "a2", "t", 1, 1) })
	r = openT(t, b.path())
	if got, err := r.Spend("t", Turn); err != nil || got.Authorization != "a2" || got.Used.Turns != 1 {
		t.Fatalf("after a crash in a renewal: %+v %v", got, err)
	}
	// budget.json written by hand two events behind is not a crash.
	old, _ := os.ReadFile(budget)
	if _, err := r.Spend("t", Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Spend("t", Turn); !errors.Is(err, ErrExhausted) {
		t.Fatal(err)
	}
	authorize(t, r, "a3", "t", 1, 1)
	if _, err := r.Spend("t", Turn); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(budget, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Spend("t", Turn); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("budget.json far behind: %v", err)
	}
}

// State changed by hand is refused after a restart, and nothing changes.
func TestMalformedStateIsRefused(t *testing.T) {
	type mutation struct {
		name string
		do   func(t *testing.T, dir string)
	}
	write := func(rel, content string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	edit := func(rel, from, to string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			data, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), from) {
				t.Fatalf("%s holds no %q: %s", rel, from, data)
			}
			if err := os.WriteFile(filepath.Join(dir, rel), []byte(strings.Replace(string(data), from, to, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(rel string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, rel)); err != nil {
				t.Fatal(err)
			}
		}
	}
	both := func(a, b func(t *testing.T, dir string)) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) { a(t, dir); b(t, dir) }
	}
	const bj, lj = "tasks/t/budget.json", "tasks/t/ledger.jsonl"
	for _, m := range []mutation{
		{"budget with only limits", write(bj, `{"limits":{"turns":10}}`)},
		{"budget empty", write(bj, ``)},
		{"budget with an unknown field", edit(bj, `"task"`, `"extra": 1, "task"`)},
		{"budget with data after it", edit(bj, "}\n", "} {}\n")},
		{"budget limit above the settings", edit(bj, `"turns": 1,`, `"turns": 10,`)},
		{"budget used turns reset", edit(bj, `"used": {
    "turns": 1`, `"used": {
    "turns": 0`)},
		{"budget used revisions below zero", edit(bj, `"revisions": 0`, `"revisions": -1`)},
		{"budget of another task", edit(bj, `"task": "t"`, `"task": "other"`)},
		{"budget of another authorization", edit(bj, `"authorization": "a1"`, `"authorization": "a2"`)},
		{"budget without a person", edit(bj, `"by": "owner (synthetic)"`, `"by": ""`)},
		{"ledger removed", remove(lj)},
		{"ledger with a partial line", edit(lj, "}\n", "}\n{\"at\"")},
		{"ledger with an unknown event", edit(lj, `"event":"spent"`, `"event":"refunded"`)},
		{"ledger and budget above the settings", both(edit(lj, `"turns":1,`, `"turns":10,`), edit(bj, `"turns": 1,`, `"turns": 10,`))},
		{"ledger spend with a wrong count", edit(lj, `"used":1`, `"used":0`)},
		{"ledger with a time that is not a date", edit(lj, `"at":"2026-12-18T12:00:00Z"`, `"at":"yesterday"`)},
		{"ledger with a time out of range", edit(lj, `"at":"2026-12-18T12:00:00Z"`, `"at":"2026-13-18T12:00:00Z"`)},
		{"ledger with a time not in UTC", edit(lj, `"at":"2026-12-18T12:00:00Z"`, `"at":"2026-12-18T13:00:00+01:00"`)},
		{"ledger with a time at offset zero but not Z", edit(lj, `"at":"2026-12-18T12:00:00Z"`, `"at":"2026-12-18T12:00:00+00:00"`)},
		{"ledger with a one-digit hour", edit(lj, `"at":"2026-12-18T12:00:00Z"`, `"at":"2026-12-18T1:00:00Z"`)},
		{"ledger with a comma before the fraction", edit(lj, `"at":"2026-12-18T12:00:00Z"`, `"at":"2026-12-18T12:00:00,1Z"`)},
		{"ledger spend of another task", edit(lj, `"task":"t","authorization":"a1","kind"`, `"task":"u","authorization":"a1","kind"`)},
		{"authorization of another task", write("authorizations/a1", "other\n")},
		{"authorization file removed", remove("authorizations/a1")},
		{"budget with data past 64 KiB", edit(bj, "\n}\n", "\n}"+strings.Repeat(" ", maxJSON)+"x\n")},
		{"ledger and budget with a person too long", both(
			edit(lj, `"by":"owner (synthetic)"`, `"by":"`+strings.Repeat("o", MaxBy+1)+`"`),
			edit(bj, `"by": "owner (synthetic)"`, `"by": "`+strings.Repeat("o", MaxBy+1)+`"`))},
	} {
		t.Run(strings.ReplaceAll(m.name, " ", "_"), func(t *testing.T) {
			b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
			authorize(t, b, "a1", "t", 1, 1)
			if _, err := b.Spend("t", Turn); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Spend("t", Turn); !errors.Is(err, ErrExhausted) {
				t.Fatal(err)
			}
			m.do(t, b.path())
			before := snapshot(t, b.path())
			r := openT(t, b.path())
			for _, kind := range []Kind{Turn, Revision} {
				if got, err := r.Spend("t", kind); !errors.Is(err, ErrCorrupt) {
					t.Errorf("spend %s: %+v %v, want ErrCorrupt", kind, got, err)
				}
			}
			if _, err := r.Budget("t"); !errors.Is(err, ErrCorrupt) {
				t.Errorf("budget: %v", err)
			}
			if _, err := r.Evidence("t"); !errors.Is(err, ErrCorrupt) {
				t.Errorf("evidence: %v", err)
			}
			if _, err := r.Authorize(Authorization{ID: "a9", Task: "t", By: "o", Limits: Limits{Turns: 1, Revisions: 1}}); !errors.Is(err, ErrCorrupt) {
				t.Errorf("authorize: %v", err)
			}
			if after := snapshot(t, b.path()); !maps.Equal(before, after) {
				t.Errorf("the state changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// The evidence of five separately authorized tasks, with synthetic data.
// README.md in this folder says how to collect the same for real tasks.
func TestEvidenceOfFiveTasks(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 3, MaxRevisions: 1})
	for i := 1; i <= 5; i++ {
		task, id := fmt.Sprintf("synthetic-task-%d", i), fmt.Sprintf("synthetic-auth-%d", i)
		authorize(t, b, id, task, 2, 1)
		for n := 1; n <= 2; n++ {
			if got, err := b.Spend(task, Turn); err != nil || got.Used.Turns != n || got.Authorization != id {
				t.Fatalf("%s, turn %d: %+v %v", task, n, got, err)
			}
		}
		if _, err := b.Spend(task, Turn); !errors.Is(err, ErrExhausted) {
			t.Fatalf("%s, turn 3: %v", task, err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(b.path(), "authorizations"))
	if len(entries) != 5 {
		t.Errorf("authorizations: %d, want 5", len(entries))
	}
	for i := 1; i <= 5; i++ {
		task, id := fmt.Sprintf("synthetic-task-%d", i), fmt.Sprintf("synthetic-auth-%d", i)
		owner, err := os.ReadFile(filepath.Join(b.path(), "authorizations", id))
		if err != nil || string(owner) != task+"\n" {
			t.Errorf("authorizations/%s: %q %v", id, owner, err)
		}
		events, err := b.Evidence(task)
		if err != nil {
			t.Fatal(err)
		}
		at, pid := "2026-12-18T12:00:00Z", os.Getpid()
		want := []Event{
			{At: at, Event: "authorized", Task: task, Authorization: id, By: "owner (synthetic)", Limits: &Limits{Turns: 2, Revisions: 1}, PID: pid},
			{At: at, Event: "spent", Task: task, Authorization: id, Kind: Turn, Used: 1, Limit: 2, PID: pid},
			{At: at, Event: "spent", Task: task, Authorization: id, Kind: Turn, Used: 2, Limit: 2, PID: pid},
			{At: at, Event: "rejected", Task: task, Authorization: id, Kind: Turn, Used: 2, Limit: 2, PID: pid},
		}
		got, _ := json.Marshal(events)
		exp, _ := json.Marshal(want)
		if string(got) != string(exp) {
			t.Errorf("%s:\n got  %s\n want %s", task, got, exp)
		}
		if problem := checkEvidence(b.path(), task, events); problem != "" {
			t.Errorf("%s: %s", task, problem)
		}
		budget, err := b.Budget(task)
		if err != nil || budget != (Budget{Task: task, Authorization: id, By: "owner (synthetic)", Limits: Limits{Turns: 2, Revisions: 1}, Used: Limits{Turns: 2}}) {
			t.Errorf("%s: budget %+v %v", task, budget, err)
		}
		t.Logf("evidence %s: %s", task, got)
	}
}

// run calls Admit, Authorize and Spend once each, and fails the test if they
// do not end within 10 seconds (a FIFO would hang them).
func run(t *testing.T, b *Bounds) (errA, errB, errC error) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if s, err := b.Admit("x"); err == nil {
			_ = s.Release()
		} else {
			errA = err
		}
		_, errB = b.Authorize(Authorization{ID: "a1", Task: "t", By: "o", Limits: Limits{Turns: 1, Revisions: 1}})
		_, errC = b.Spend("t", Turn)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the calls hang")
	}
	return
}

// Writes stay in the folder: a symbolic link, a FIFO or a hard link in place
// of a file is refused, and nothing outside changes.
func TestWriteBoundary(t *testing.T) {
	for _, name := range []string{"settings.ref", "settings.sum", "slots", "tasks", "authorizations", "tasks/t", "tasks/t/budget.json", "tasks/t/ledger.jsonl", "slots/0.lock", "slots/0.ref"} {
		t.Run("link_"+strings.ReplaceAll(name, "/", "_"), func(t *testing.T) {
			b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
			outside := t.TempDir()
			target := filepath.Join(outside, "target")
			if strings.Contains(filepath.Base(name), ".") {
				if err := os.WriteFile(target, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(b.path(), name)
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(link); err != nil { // slots/ and its files exist after Init
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, outside)
			errA, errB, errC := run(t, b)
			if !errors.Is(errA, ErrUnsafePath) && !errors.Is(errB, ErrUnsafePath) && !errors.Is(errC, ErrUnsafePath) {
				t.Fatalf("no refusal: admit %v, authorize %v, spend %v", errA, errB, errC)
			}
			if after := snapshot(t, outside); !maps.Equal(before, after) {
				t.Errorf("written outside the folder: %v", after)
			}
		})
	}
	for _, name := range []string{"slots/0.lock", "slots/0.ref", "tasks/t/ledger.jsonl", "tasks/t/budget.json"} {
		t.Run("fifo_"+strings.ReplaceAll(name, "/", "_"), func(t *testing.T) {
			b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
			path := filepath.Join(b.path(), name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			errA, errB, errC := run(t, b)
			if !errors.Is(errA, ErrUnsafePath) && !errors.Is(errB, ErrUnsafePath) && !errors.Is(errC, ErrUnsafePath) {
				t.Fatalf("no refusal: admit %v, authorize %v, spend %v", errA, errB, errC)
			}
			if info, err := os.Lstat(path); err != nil || info.Mode()&fs.ModeNamedPipe == 0 {
				t.Errorf("the FIFO was replaced: %v %v", info, err)
			}
		})
	}
	// A FIFO in place of settings.json.
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "settings.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("open with a FIFO as settings: %v", err)
	}
	// A hard link to a file outside, at each name the package writes, and at
	// the temporary names the old code used. The outside file stays as it is.
	for _, name := range []string{"settings.ref", "settings.sum", "slots/0.lock", "slots/0.ref", "slots/0.json", "tasks/t/ledger.jsonl", "tasks/t/budget.json", "tasks/t/budget.json.tmp", "settings.json." + itoa(os.Getpid()) + ".tmp"} {
		t.Run("hardlink_"+strings.ReplaceAll(name, "/", "_"), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "bounds")
			outside := filepath.Join(root, "outside")
			if err := os.WriteFile(outside, []byte("outside\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(outside, path); err != nil {
				t.Fatal(err)
			}
			b, err := Init(dir, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
			switch name {
			case "settings.ref":
				// A settings.ref without settings.json is lost settings.
				if !errors.Is(err, ErrSettingsChanged) {
					t.Fatalf("init with a foreign settings.ref: %v", err)
				}
			case "slots/0.lock", "slots/0.ref":
				// Init does not take a slot file with another name, nor a
				// second name that is another file.
				if !errors.Is(err, ErrUnsafePath) && !errors.Is(err, ErrSlotChanged) {
					t.Fatalf("init with a linked slot file: %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				defer b.Close()
				_, _, _ = run(t, b)
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != "outside\n" {
				t.Errorf("the file outside changed: %q %v", data, err)
			}
		})
	}
	// The folder itself may not be a symbolic link.
	real := t.TempDir()
	if b, err := Init(real, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1}); err != nil {
		t.Fatal(err)
	} else {
		b.Close()
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("open through a link: %v", err)
	}
}

// An open folder keeps writing to itself after its path is renamed and a
// symbolic link to another folder takes the path.
func TestRootReplacedAfterOpen(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	dir := b.path()
	moved := dir + ".moved"
	other := filepath.Join(t.TempDir(), "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	errA, errB, errC := run(t, b)
	if errA != nil || errB != nil || errC != nil {
		t.Fatalf("admit %v, authorize %v, spend %v", errA, errB, errC)
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Errorf("written to the other folder: %v", entries)
	}
	for _, rel := range []string{"slots/0.lock", "authorizations/a1", "tasks/t/ledger.jsonl", "tasks/t/budget.json"} {
		if _, err := os.Lstat(filepath.Join(moved, rel)); err != nil {
			t.Errorf("not in the open folder: %s: %v", rel, err)
		}
	}
}

// No name of the folder's path may be a symbolic link: not the last one with
// a trailing slash, and not one before it. Nothing is written through it.
func TestRootPathWithoutLinks(t *testing.T) {
	s := Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1}
	outside := t.TempDir()
	if b, err := Init(filepath.Join(outside, "bounds"), s); err != nil {
		t.Fatal(err)
	} else {
		b.Close()
	}
	links := t.TempDir()
	toOutside := filepath.Join(links, "parent")
	toBounds := filepath.Join(links, "bounds")
	if err := os.Symlink(outside, toOutside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "bounds"), toBounds); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, outside)
	for _, dir := range []string{toOutside + "/", toOutside + "/new", toOutside + "/new/", toOutside + "/bounds", toOutside + "/bounds/", toBounds, toBounds + "/", toBounds + "/."} {
		if b, err := Init(dir, s); !errors.Is(err, ErrUnsafePath) {
			if b != nil {
				b.Close()
			}
			t.Errorf("Init(%q): %v, want ErrUnsafePath", dir, err)
		}
		if b, err := Open(dir); !errors.Is(err, ErrUnsafePath) {
			if b != nil {
				b.Close()
			}
			t.Errorf("Open(%q): %v, want ErrUnsafePath", dir, err)
		}
	}
	if after := snapshot(t, outside); !maps.Equal(before, after) {
		t.Errorf("written through a link:\nbefore %v\nafter  %v", before, after)
	}
	// Paths without links work, with a trailing slash and relative too.
	dir := filepath.Join(t.TempDir(), "a", "b") + "/"
	if b, err := Init(dir, s); err != nil {
		t.Fatalf("Init(%q): %v", dir, err)
	} else {
		b.Close()
	}
	if b, err := Open(dir); err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	} else {
		b.Close()
	}
	t.Chdir(filepath.Dir(filepath.Dir(dir)))
	if b, err := Open("./b/"); err != nil {
		t.Fatalf("Open relative: %v", err)
	} else {
		b.Close()
	}
}

// The ledgers hold every grant. An ID stays used after its authorization
// file is removed, and the task whose ledger names it is refused.
func TestGrantHistoryOutlivesItsFile(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 2, MaxRevisions: 1})
	authorize(t, b, "a", "t", 1, 1)
	if _, err := b.Spend("t", Turn); err != nil {
		t.Fatal(err)
	}
	authorize(t, b, "b", "t", 1, 1)
	if err := os.Remove(filepath.Join(b.path(), "authorizations", "a")); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, filepath.Join(b.path(), "authorizations"))
	beforeT := snapshot(t, filepath.Join(b.path(), "tasks", "t"))
	r := openT(t, b.path())
	if _, err := r.Authorize(Authorization{ID: "a", Task: "u", By: "o", Limits: Limits{Turns: 1, Revisions: 1}}); !errors.Is(err, ErrAuthorizationUsed) {
		t.Fatalf("an ID from another task's ledger: %v", err)
	}
	if _, err := r.Spend("u", Turn); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("task u: %v", err)
	}
	if _, err := r.Spend("t", Turn); !errors.Is(err, ErrCorrupt) {
		t.Errorf("spend on t: %v", err)
	}
	if _, err := r.Budget("t"); !errors.Is(err, ErrCorrupt) {
		t.Errorf("budget of t: %v", err)
	}
	if _, err := r.Evidence("t"); !errors.Is(err, ErrCorrupt) {
		t.Errorf("evidence of t: %v", err)
	}
	if after := snapshot(t, filepath.Join(b.path(), "authorizations")); !maps.Equal(before, after) {
		t.Errorf("authorizations changed: %v", after)
	}
	if after := snapshot(t, filepath.Join(b.path(), "tasks", "t")); !maps.Equal(beforeT, after) {
		t.Errorf("task t changed: %v", after)
	}
	// A foreign owner of an old grant is refused too.
	if err := os.WriteFile(filepath.Join(b.path(), "authorizations", "a"), []byte("u\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Evidence("t"); !errors.Is(err, ErrCorrupt) {
		t.Errorf("evidence of t with a foreign old owner: %v", err)
	}
}

// Recovery after a crash between the ledger and budget.json checks the
// owners first: with a missing or foreign owner, nothing is written.
func TestRecoveryChecksOwnersFirst(t *testing.T) {
	for _, owner := range []string{"", "u\n"} {
		b := initT(t, Settings{Slots: 1, MaxTurns: 2, MaxRevisions: 1})
		authorize(t, b, "a1", "t", 1, 1)
		budget := filepath.Join(b.path(), "tasks", "t", "budget.json")
		auth := filepath.Join(b.path(), "authorizations", "a1")
		if err := os.Remove(budget); err != nil {
			t.Fatal(err)
		}
		var err error
		if owner == "" {
			err = os.Remove(auth)
		} else {
			err = os.WriteFile(auth, []byte(owner), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		before := snapshot(t, b.path())
		r := openT(t, b.path())
		if _, err := r.Evidence("t"); !errors.Is(err, ErrCorrupt) {
			t.Errorf("owner %q: evidence %v", owner, err)
		}
		if _, err := r.Budget("t"); !errors.Is(err, ErrCorrupt) {
			t.Errorf("owner %q: budget %v", owner, err)
		}
		if after := snapshot(t, b.path()); !maps.Equal(before, after) {
			t.Errorf("owner %q: the state changed:\nbefore %v\nafter  %v", owner, before, after)
		}
	}
}

// Every By that Authorize accepts stays readable and renewable, whatever
// JSON escaping makes of it; a larger or invalid one is refused before
// anything changes.
func TestPersonIsBounded(t *testing.T) {
	// The largest budget.json the package can write fits in what it reads.
	worst := strings.Repeat("<", MaxBy) // each byte becomes \u003c
	big, err := json.MarshalIndent(Budget{Task: strings.Repeat("t", 64), Authorization: strings.Repeat("a", 64), By: worst,
		Limits: Limits{Turns: CapTurns, Revisions: CapRevisions}, Used: Limits{Turns: CapTurns, Revisions: CapRevisions}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if len(big)+1 > maxJSON {
		t.Fatalf("the largest budget.json is %d bytes, above %d", len(big)+1, maxJSON)
	}
	b := initT(t, Settings{Slots: 1, MaxTurns: 2, MaxRevisions: 1})
	for i, by := range []string{worst, strings.Repeat("\u2028", MaxBy/3), strings.Repeat(`"\`, MaxBy/2), strings.Repeat("é", MaxBy/2)} {
		id := "ok-" + itoa(i)
		got, err := b.Authorize(Authorization{ID: id, Task: "t", By: by, Limits: Limits{Turns: 2, Revisions: 1}})
		if err != nil {
			t.Fatalf("By of %d bytes: %v", len(by), err)
		}
		if _, err := b.Spend("t", Turn); err != nil {
			t.Fatalf("spend after By %d: %v", i, err)
		}
		r := openT(t, b.path())
		if cur, err := r.Budget("t"); err != nil || cur.By != by || cur.Authorization != got.Authorization {
			t.Fatalf("budget after By %d: %v", i, err)
		}
	}
	dir := b.path()
	before := snapshot(t, dir)
	for _, by := range []string{strings.Repeat("o", MaxBy+1), strings.Repeat("x", 1<<16), "a\nb", "tab\there", "\xff"} {
		if _, err := b.Authorize(Authorization{ID: "refused", Task: "t", By: by, Limits: Limits{Turns: 1, Revisions: 1}}); err == nil {
			t.Errorf("By of %d bytes %q...: accepted", len(by), by[:min(len(by), 8)])
		}
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Errorf("a refused By changed the state")
	}
	if cur, err := b.Budget("t"); err != nil || cur.Authorization != "ok-3" {
		t.Fatalf("the previous grant: %+v %v", cur, err)
	}
	// A refused By does not use its ID up.
	authorize(t, b, "refused", "t", 1, 1)
}

// waitFor polls cond until it holds, or fails the test after 10 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 10 seconds for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// flockWaiter reports whether this process waits for a flock on the file
// with inode ino, as /proc/locks shows it ("-> FLOCK ... pid maj:min:ino").
func flockWaiter(t *testing.T, ino uint64) bool {
	t.Helper()
	data, err := os.ReadFile("/proc/locks")
	if err != nil {
		t.Fatal(err)
	}
	pid, suffix := itoa(os.Getpid()), ":"+strconv.FormatUint(ino, 10)
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 7 && f[1] == "->" && f[2] == "FLOCK" && f[5] == pid && strings.HasSuffix(f[6], suffix) {
			return true
		}
	}
	return false
}

// A second spend waits for the first, even if the lock file of the old
// layout is renamed and replaced while the first one holds the task: the
// lock is the task's folder itself. Of two spends of a one-turn budget,
// exactly one succeeds.
func TestReplacedTaskLockDuringSpend(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	authorize(t, b, "a1", "t", 1, 1)
	task := filepath.Join(b.path(), "tasks", "t")
	info, err := os.Stat(task)
	if err != nil {
		t.Fatal(err)
	}
	ino := info.Sys().(*syscall.Stat_t).Ino

	first, second := openT(t, b.path()), openT(t, b.path())
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	// Now is called when the spend is recorded, after the budget is loaded.
	first.Now = func() time.Time {
		once.Do(func() { close(paused); <-resume })
		return fixedClock()
	}
	errFirst, errSecond := make(chan error, 1), make(chan error, 1)
	go func() { _, err := first.Spend("t", Turn); errFirst <- err }()
	<-paused

	lock := filepath.Join(task, "lock")
	if err := os.Rename(lock, lock+".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() { _, err := second.Spend("t", Turn); errSecond <- err }()
	// The second spend either waits for the task's lock or, wrongly, ends
	// without waiting.
	var got []error
	waitFor(t, "the second spend to wait or end", func() bool {
		select {
		case err := <-errSecond:
			got = append(got, err)
			return true
		default:
			return flockWaiter(t, ino)
		}
	})
	close(resume)
	got = append(got, <-errFirst)
	if len(got) == 1 {
		got = append(got, <-errSecond)
	}
	ok := 0
	for _, err := range got {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrExhausted):
			t.Fatalf("spend: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d spends of a one-turn budget succeeded: %v", ok, got)
	}
	if budget, err := b.Budget("t"); err != nil || budget.Used.Turns != 1 {
		t.Fatalf("after the spends: %+v %v", budget, err)
	}
}

// A task folder renamed and replaced while a call waits for its lock is
// refused, and the call changes nothing.
func TestReplacedTaskFolderDuringWait(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
	authorize(t, b, "a1", "t", 2, 1)
	task := filepath.Join(b.path(), "tasks", "t")
	holder, err := os.Open(task)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(task)
	ino := info.Sys().(*syscall.Stat_t).Ino
	done := make(chan error, 1)
	go func() { _, err := b.Spend("t", Turn); done <- err }()
	waitFor(t, "the spend to wait for the task's lock", func() bool { return flockWaiter(t, ino) })
	if err := os.Rename(task, task+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(task, 0o700); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, b.path())
	holder.Close()
	if err := <-done; !errors.Is(err, ErrCorrupt) {
		t.Fatalf("spend after the folder was replaced: %v", err)
	}
	if after := snapshot(t, b.path()); !maps.Equal(before, after) {
		t.Fatalf("the refused spend changed files: %v", after)
	}
}

// setSlotInode writes inode ino for slot n into settings.json in place, and
// its new SHA-256 into settings.sum, as if the file system had given that
// number to the file Init created.
func setSlotInode(t *testing.T, dir string, n int, ino uint64) {
	t.Helper()
	path := filepath.Join(dir, "settings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f settingsFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	f.SlotInodes[n] = ino
	data, _ = json.Marshal(f)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum, _ := json.Marshal(sumFile{SHA256: digest(data)})
	if err := os.WriteFile(filepath.Join(dir, "settings.sum"), sum, 0o600); err != nil {
		t.Fatal(err)
	}
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

// A slot file is known by its two names, not by its inode number alone. Each
// case makes a replacement carry the recorded number, as a file system that
// reuses a freed inode would, so the test does not depend on the allocator.
func TestSlotIdentityIsNotAnInodeNumber(t *testing.T) {
	two := Settings{Slots: 2, MaxTurns: 1, MaxRevisions: 1}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, slots string) string // returns the file that gets the recorded number
		want   error
	}{
		{"both names removed, a new file at the lock name", func(t *testing.T, slots string) string {
			for _, n := range []string{"0.lock", "0.ref"} {
				if err := os.Remove(filepath.Join(slots, n)); err != nil {
					t.Fatal(err)
				}
			}
			mustWrite(t, filepath.Join(slots, "0.lock"))
			return "0.lock"
		}, ErrSlotChanged},
		{"both names removed, a new file with both names", func(t *testing.T, slots string) string {
			for _, n := range []string{"0.lock", "0.ref"} {
				if err := os.Remove(filepath.Join(slots, n)); err != nil {
					t.Fatal(err)
				}
			}
			mustWrite(t, filepath.Join(slots, "0.lock"))
			if err := os.Link(filepath.Join(slots, "0.lock"), filepath.Join(slots, "0.ref")); err != nil {
				t.Fatal(err)
			}
			return "0.lock"
		}, ErrSlotChanged},
		{"both names removed, a new pair with a token of its own", func(t *testing.T, slots string) string {
			for _, n := range []string{"0.lock", "0.ref"} {
				if err := os.Remove(filepath.Join(slots, n)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(slots, "0.lock"), []byte(strings.Repeat("0", 32)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(filepath.Join(slots, "0.lock"), filepath.Join(slots, "0.ref")); err != nil {
				t.Fatal(err)
			}
			return "0.lock"
		}, ErrSlotChanged},
		{"lock name replaced, second name kept", func(t *testing.T, slots string) string {
			if err := os.Remove(filepath.Join(slots, "0.lock")); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(slots, "0.lock"))
			return "0.lock"
		}, ErrSlotChanged},
		{"second name removed", func(t *testing.T, slots string) string {
			if err := os.Remove(filepath.Join(slots, "0.ref")); err != nil {
				t.Fatal(err)
			}
			return "0.lock"
		}, ErrSlotChanged},
		{"second name replaced", func(t *testing.T, slots string) string {
			if err := os.Remove(filepath.Join(slots, "0.ref")); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(slots, "0.ref"))
			return "0.lock"
		}, ErrSlotChanged},
		{"a third name", func(t *testing.T, slots string) string {
			if err := os.Link(filepath.Join(slots, "0.lock"), filepath.Join(t.TempDir(), "third")); err != nil {
				t.Fatal(err)
			}
			return "0.lock"
		}, ErrUnsafePath},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := initT(t, two)
			slots := filepath.Join(b.path(), "slots")
			setSlotInode(t, b.path(), 0, inode(t, filepath.Join(slots, c.change(t, slots))))
			for _, r := range []*Bounds{openT(t, b.path()), openT(t, b.path())} {
				if _, err := r.Admit("x"); !errors.Is(err, c.want) {
					t.Fatalf("admit: %v, want %v", err, c.want)
				}
			}
			i, err := Init(b.path(), two)
			if err != nil {
				t.Fatalf("init again: %v", err)
			}
			defer i.Close()
			if _, err := i.Admit("x"); !errors.Is(err, c.want) {
				t.Fatalf("admit after init again: %v, want %v", err, c.want)
			}
		})
	}
}

func mustWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// checkSlot binds a slot to both names, to two names exactly, to the
// recorded inode and to the file system of settings.json.
func TestCheckSlot(t *testing.T) {
	good := syscall.Stat_t{Ino: 7, Dev: 3, Nlink: 2}
	for _, c := range []struct {
		name      string
		lock, ref syscall.Stat_t
		ino, dev  uint64
		want      error
	}{
		{"the file Init created", good, good, 7, 3, nil},
		{"another file system than settings.json", good, good, 7, 4, ErrSlotChanged},
		{"another inode than recorded", good, good, 8, 3, ErrSlotChanged},
		{"second name on another file system", good, syscall.Stat_t{Ino: 7, Dev: 4, Nlink: 2}, 7, 3, ErrSlotChanged},
		{"second name another file", good, syscall.Stat_t{Ino: 9, Dev: 3, Nlink: 1}, 7, 3, ErrSlotChanged},
		{"one name", syscall.Stat_t{Ino: 7, Dev: 3, Nlink: 1}, syscall.Stat_t{Ino: 7, Dev: 3, Nlink: 1}, 7, 3, ErrUnsafePath},
		{"three names", syscall.Stat_t{Ino: 7, Dev: 3, Nlink: 3}, syscall.Stat_t{Ino: 7, Dev: 3, Nlink: 3}, 7, 3, ErrUnsafePath},
	} {
		if err := checkSlot(0, &c.lock, &c.ref, c.ino, c.dev); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

// A task folder moved away during a spend, with its ledger and budget.json
// moved into a new folder at the old name, does not let a one-turn budget
// be spent twice. Moved after the budget was loaded and before the append,
// the spend finds its ledger gone and fails without creating a ledger in the
// old folder. Moved just after the append, the spend fails, and the moved
// ledger counts it. Either way a second handle gets no more than the grant.
func TestTaskFolderMovedAfterLoad(t *testing.T) {
	for _, c := range []struct {
		name      string
		afterLoad bool
		wantOK    int // spends of the second handle that succeed
	}{{"before the append", true, 1}, {"after the append", false, 0}} {
		t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) {
			b := initT(t, Settings{Slots: 1, MaxTurns: 5, MaxRevisions: 2})
			authorize(t, b, "a1", "t", 1, 1)
			task := filepath.Join(b.path(), "tasks", "t")
			away := filepath.Join(b.path(), "away")
			move := func() {
				if err := os.Rename(task, away); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(task, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"ledger.jsonl", "budget.json"} {
					if err := os.Rename(filepath.Join(away, name), filepath.Join(task, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			first := openT(t, b.path())
			if c.afterLoad {
				// Now is called in record, after the budget is loaded and
				// before the append.
				first.Now = func() time.Time { move(); return fixedClock() }
			} else {
				first.afterAppend = move
			}
			if _, err := first.Spend("t", Turn); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("spend while the folder moved: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(away, "ledger.jsonl")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a ledger was created in the old folder: %v", err)
			}
			second := openT(t, b.path())
			ok := 0
			for range 2 {
				switch _, err := second.Spend("t", Turn); {
				case err == nil:
					ok++
				case !errors.Is(err, ErrExhausted):
					t.Fatalf("second handle: %v", err)
				}
			}
			if ok != c.wantOK {
				t.Fatalf("%d spends of the second handle succeeded, want %d", ok, c.wantOK)
			}
			if budget, err := second.Budget("t"); err != nil || budget.Used.Turns != 1 {
				t.Fatalf("after the spends: %+v %v", budget, err)
			}
		})
	}
}

// Slot files left by an Init that crashed before it wrote settings.json are
// taken by the next Init: an empty file gets a token, a file with a token and
// its second name keeps that token. A leftover with other content is refused.
func TestInitTakesLeftSlotFiles(t *testing.T) {
	two := Settings{Slots: 2, MaxTurns: 1, MaxRevisions: 1}
	dir := filepath.Join(t.TempDir(), "bounds")
	slots := filepath.Join(dir, "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(slots, "0.lock"))
	token := strings.Repeat("ab", 16)
	if err := os.WriteFile(filepath.Join(slots, "1.lock"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(slots, "1.lock"), filepath.Join(slots, "1.ref")); err != nil {
		t.Fatal(err)
	}
	b, err := Init(dir, two)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.slotTokens[1] != token || !tokenPattern.MatchString(b.slotTokens[0]) {
		t.Fatalf("tokens: %v", b.slotTokens)
	}
	if data, _ := os.ReadFile(filepath.Join(slots, "0.lock")); string(data) != b.slotTokens[0]+"\n" {
		t.Fatalf("slot 0: %q", data)
	}
	for range 2 {
		if _, err := b.Admit("x"); err != nil {
			t.Fatal(err)
		}
	}

	dir = filepath.Join(t.TempDir(), "bounds")
	slots = filepath.Join(dir, "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slots, "0.lock"), []byte("synthetic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(dir, two); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("a leftover with other content: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("settings.json after a refused Init: %v", err)
	}
}

// A crash before Init committed its settings leaves no settings.ref, so the
// next Init takes the folder as new (see TestInitTakesLeftSlotFiles); nobody
// can have been admitted, since Admit needs settings.ref. A crash between
// settings.json and settings.ref leaves a folder that Admit refuses until
// Init completes it. A settings.ref or a settings.json that is another file,
// or a third name, is refused. (Lost settings with a live holder are
// TestLostSettingsKeepALiveSlot.)
func TestInitAfterCrashBeforeCommit(t *testing.T) {
	s := Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1}

	// Before the commit: slot files, but neither settings.json nor settings.ref.
	dir := filepath.Join(t.TempDir(), "bounds")
	if err := os.MkdirAll(filepath.Join(dir, "slots"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "slots", "0.lock"))
	b, err := Init(dir, s)
	if err != nil {
		t.Fatalf("Init after a crash before the commit: %v", err)
	}
	if inode(t, filepath.Join(dir, "settings.json")) != inode(t, filepath.Join(dir, "settings.ref")) {
		t.Fatal("settings.ref is not a second name of settings.json")
	}
	slot, err := b.Admit("x")
	if err != nil {
		t.Fatal(err)
	}
	slot.Release()
	b.Close()

	// Between settings.json and settings.ref. Neither a Bounds opened before
	// nor Open goes on; Init completes the folder.
	r := openT(t, dir)
	if err := os.Remove(filepath.Join(dir, "settings.ref")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Admit("x"); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("admit without settings.ref: %v", err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("Open without settings.ref: %v", err)
	}
	if b, err := Init(dir, s); err != nil {
		t.Fatalf("Init completes settings.ref: %v", err)
	} else {
		b.Close()
	}
	if slot, err := r.Admit("x"); err != nil {
		t.Fatalf("admit after Init completed the folder: %v", err)
	} else {
		slot.Release()
	}

	// settings.ref is another file.
	ref := filepath.Join(dir, "settings.ref")
	data, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ref, ref+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ref, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(dir, s); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("Init with another settings.ref: %v", err)
	}
	if _, err := r.Admit("x"); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("admit with another settings.ref: %v", err)
	}
	if err := os.Rename(ref+".old", ref); err != nil {
		t.Fatal(err)
	}

	// settings.json replaced after Open, with the same content.
	js := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(js+".new", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(js, js+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(js+".new", js); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Admit("x"); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("admit with a replaced settings.json: %v", err)
	}
	if err := os.Rename(js+".old", js); err != nil {
		t.Fatal(err)
	}

	// A third name.
	if err := os.Link(js, js+".third"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Admit("x"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("admit with a third name of settings.json: %v", err)
	}
	if err := os.Remove(js + ".third"); err != nil {
		t.Fatal(err)
	}
	if slot, err := r.Admit("x"); err != nil {
		t.Fatalf("admit with the original names back: %v", err)
	} else {
		slot.Release()
	}
}

// noSecondGrant checks that task u got no grant and id no reservation.
func noSecondGrant(t *testing.T, dir, id string) {
	t.Helper()
	for _, rel := range []string{"authorizations/" + id, "tasks/u/ledger.jsonl", "tasks/u/budget.json"} {
		if _, err := os.Lstat(filepath.Join(dir, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written: %v", rel, err)
		}
	}
}

// A ledger without its final newline still holds the grant in its last
// line. After the authorization file is lost, Authorize of another task
// with that ID, or any ID, fails closed and writes no grant and no
// reservation.
func TestUnterminatedLedgerAfterOwnerLoss(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	authorize(t, b, "a", "t", 1, 1)
	lj := filepath.Join(b.path(), "tasks", "t", "ledger.jsonl")
	data, err := os.ReadFile(lj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lj, []byte(strings.TrimSuffix(string(data), "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(b.path(), "authorizations", "a")); err != nil {
		t.Fatal(err)
	}
	beforeT := snapshot(t, filepath.Join(b.path(), "tasks", "t"))
	r := openT(t, b.path())
	for _, id := range []string{"a", "b"} {
		if _, err := r.Authorize(Authorization{ID: id, Task: "u", By: "o", Limits: Limits{Turns: 1, Revisions: 1}}); !errors.Is(err, ErrCorrupt) {
			t.Errorf("authorize u with %s: %v, want ErrCorrupt", id, err)
		}
		noSecondGrant(t, b.path(), id)
	}
	if after := snapshot(t, filepath.Join(b.path(), "tasks", "t")); !maps.Equal(beforeT, after) {
		t.Errorf("task t changed: %v", after)
	}
}

// While another call holds a task's lock and its ledger ends in a line it
// has not finished, Authorize of another task returns ErrLedgerBusy without
// waiting and writes nothing. Once the line is complete, the grant in it
// keeps the ID used, even without its authorization file.
func TestAuthorizeDuringAnAppend(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	authorize(t, b, "a", "t", 1, 1)
	taskDir := filepath.Join(b.path(), "tasks", "t")
	// The writer: it holds the lock of tasks/t, as every call on t does.
	writer, err := os.Open(taskDir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := syscall.Flock(int(writer.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	limits := Limits{Turns: 1, Revisions: 1}
	line, _ := json.Marshal(Event{At: "2026-12-18T12:00:00Z", Event: "authorized", Task: "t", Authorization: "c", By: "o", Limits: &limits, PID: 1})
	ledger, err := os.OpenFile(filepath.Join(taskDir, "ledger.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	for _, part := range [][]byte{line[:10], line[10:]} { // half a line, then a whole one without its newline
		if _, err := ledger.Write(part); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"c", "d"} {
			if _, err := b.Authorize(Authorization{ID: id, Task: "u", By: "o", Limits: limits}); !errors.Is(err, ErrLedgerBusy) {
				t.Fatalf("authorize u with %s during the append: %v, want ErrLedgerBusy", id, err)
			}
			noSecondGrant(t, b.path(), id)
		}
	}
	if _, err := ledger.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(writer.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Authorize(Authorization{ID: "c", Task: "u", By: "o", Limits: limits}); !errors.Is(err, ErrAuthorizationUsed) {
		t.Fatalf("authorize u with the appended ID: %v", err)
	}
	noSecondGrant(t, b.path(), "c")
	authorize(t, b, "d", "u", 1, 1)
}

// Open trusts only the settings that Init committed. A settings.json
// replaced by a valid file with higher limits, while settings.ref still
// names the original, is refused, and no grant above the committed cap can
// be written through any handle.
func TestOpenRefusesReplacedSettings(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	dir := b.path()
	js := filepath.Join(dir, "settings.json")
	data, err := os.ReadFile(js)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	f["max_turns"] = 2
	higher, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(js+".new", higher, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(js+".new", js); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	if r, err := Open(dir); !errors.Is(err, ErrSettingsChanged) {
		if err == nil {
			r.Close()
		}
		t.Fatalf("Open with a replaced settings.json: %v", err)
	}
	if _, err := Init(dir, Settings{Slots: 1, MaxTurns: 2, MaxRevisions: 1}); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("Init with a replaced settings.json: %v", err)
	}
	// The handle opened before keeps the committed cap.
	if _, err := b.Authorize(Authorization{ID: "a", Task: "t", By: "owner (synthetic)", Limits: Limits{Turns: 2, Revisions: 1}}); err == nil {
		t.Fatal("a grant above the committed cap was written")
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("the folder changed:\nbefore %v\nafter  %v", before, after)
	}
}

// A crash after provision linked settings.json and before it removed the
// temporary name leaves both names on one file and no settings.ref. Init
// removes the temporary name and completes the folder.
func TestInitAfterCrashBetweenLinkAndUnlink(t *testing.T) {
	s := Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1}
	b := initT(t, s)
	dir := b.path()
	js := filepath.Join(dir, "settings.json")
	if err := os.Remove(filepath.Join(dir, "settings.ref")); err != nil {
		t.Fatal(err)
	}
	tmp := js + ".0123456789abcdef.tmp"
	if err := os.Link(js, tmp); err != nil {
		t.Fatal(err)
	}
	r, err := Init(dir, s)
	if err != nil {
		t.Fatalf("Init after a crash between link and unlink: %v", err)
	}
	defer r.Close()
	if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temporary name is still there: %v", err)
	}
	if inode(t, js) != inode(t, filepath.Join(dir, "settings.ref")) {
		t.Fatal("settings.ref is not a second name of settings.json")
	}
	slot, err := r.Admit("x")
	if err != nil {
		t.Fatal(err)
	}
	slot.Release()

	// A second name of another form is not removed: Init refuses.
	if err := os.Remove(filepath.Join(dir, "settings.ref")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.Link(js, other); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(dir, s); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("Init with a second name of another form: %v", err)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("the other name was removed: %v", err)
	}
}

// Admit writes history only into the slots/ folder it checked. If slots/
// moves out of the folder while Admit runs, Admit fails with
// ErrSlotChanged, writes nothing into the moved folder, and drops the
// flock it took.
func TestAdmitHistoryStaysInTheFolder(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	dir := b.path()
	away := filepath.Join(filepath.Dir(dir), "slots-away")
	var before map[string]string
	b.Now = func() time.Time {
		if err := os.Rename(filepath.Join(dir, "slots"), away); err != nil {
			t.Fatal(err)
		}
		before = snapshot(t, away)
		return fixedClock()
	}
	if _, err := b.Admit("x"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("admit while slots/ moved: %v", err)
	}
	if after := snapshot(t, away); !maps.Equal(before, after) {
		t.Fatalf("the moved folder changed:\nbefore %v\nafter  %v", before, after)
	}
	// The flock was dropped: the slot file can be locked again.
	f, err := os.Open(filepath.Join(away, "0.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the slot is still locked after the failed Admit: %v", err)
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

	// With slots/ back, Admit works and writes history in the folder.
	if err := os.Rename(away, filepath.Join(dir, "slots")); err != nil {
		t.Fatal(err)
	}
	b.Now = fixedClock
	slot, err := b.Admit("x")
	if err != nil {
		t.Fatal(err)
	}
	slot.Release()
	if _, err := os.Lstat(filepath.Join(dir, "slots", "0.json")); err != nil {
		t.Fatalf("no history in the folder: %v", err)
	}
}

// An edit of settings.json in place keeps its inode and both its names, so
// only settings.sum, the SHA-256 that Init wrote in a file of its own, shows
// it. A same-length edit that raises max_turns from 1 to 2 fails Open, Init
// with either settings, and Admit through a handle opened before, and no
// grant or spend above the committed cap is written.
func TestInPlaceSettingsEdit(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	dir := b.path()
	js := filepath.Join(dir, "settings.json")
	data, err := os.ReadFile(js)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), `"max_turns": 1,`, `"max_turns": 2,`, 1)
	if edited == string(data) || len(edited) != len(data) {
		t.Fatalf("no same-length edit of max_turns in %s", data)
	}
	ino := inode(t, js)
	if err := os.WriteFile(js, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if inode(t, js) != ino || inode(t, filepath.Join(dir, "settings.ref")) != ino {
		t.Fatal("the edit did not keep the inode and both names")
	}
	before := snapshot(t, dir)
	if r, err := Open(dir); !errors.Is(err, ErrSettingsChanged) {
		if err == nil {
			r.Close()
		}
		t.Fatalf("Open after an edit in place: %v", err)
	}
	for _, s := range []Settings{{Slots: 1, MaxTurns: 2, MaxRevisions: 1}, {Slots: 1, MaxTurns: 1, MaxRevisions: 1}} {
		if r, err := Init(dir, s); !errors.Is(err, ErrSettingsChanged) {
			if err == nil {
				r.Close()
			}
			t.Fatalf("Init %+v after an edit in place: %v", s, err)
		}
	}
	if slot, err := b.Admit("x"); !errors.Is(err, ErrSettingsChanged) {
		if err == nil {
			slot.Release()
		}
		t.Fatalf("admit after an edit in place: %v", err)
	}
	if _, err := b.Authorize(Authorization{ID: "a", Task: "t", By: "owner (synthetic)", Limits: Limits{Turns: 2, Revisions: 1}}); err == nil {
		t.Fatal("a grant above the committed cap was written")
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("the folder changed:\nbefore %v\nafter  %v", before, after)
	}
	// With the committed content back, the folder opens again.
	if err := os.WriteFile(js, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := openT(t, dir)
	if r.Settings().MaxTurns != 1 {
		t.Fatalf("settings after the content is back: %+v", r.Settings())
	}
}

// Authorize serializes the scan of the ledgers through the grant, across
// handles, and checks its reservation again right before it appends. Here
// task u's reservation of x is removed after it was made, and a second
// handle authorizes task v with x at that moment. u fails with ErrCorrupt
// and writes no grant; v waits for u, then gets x. Exactly one ledger
// grants x, and it is the one that authorizations/x names.
func TestGrantOwnerLostBeforeAppend(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	dir := b.path()
	r := openT(t, dir)
	defer r.Close()
	limits := Limits{Turns: 1, Revisions: 1}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	rootIno := info.Sys().(*syscall.Stat_t).Ino
	done := make(chan error, 1)
	hooked := false
	b.Now = func() time.Time {
		if !hooked {
			hooked = true
			if err := os.Remove(filepath.Join(dir, "authorizations", "x")); err != nil {
				t.Error(err)
			}
			go func() {
				_, err := r.Authorize(Authorization{ID: "x", Task: "v", By: "owner (synthetic)", Limits: limits})
				done <- err
			}()
			// With the folder's lock, v waits for u. Without it, v scans
			// and grants here, while u is between its scan and its append.
			waitFor(t, "authorize v to wait for the folder's lock or end", func() bool {
				select {
				case err := <-done:
					t.Errorf("authorize v completed while u held its reservation: %v", err)
					done <- err
					return true
				default:
					return flockWaiter(t, rootIno)
				}
			})
		}
		return fixedClock()
	}
	_, errU := b.Authorize(Authorization{ID: "x", Task: "u", By: "owner (synthetic)", Limits: limits})
	errV := <-done
	if !errors.Is(errU, ErrCorrupt) {
		t.Errorf("authorize u after its reservation was lost: %v, want ErrCorrupt", errU)
	}
	if errV != nil {
		t.Errorf("authorize v after u failed: %v", errV)
	}
	grants := 0
	for _, task := range []string{"u", "v"} {
		data, err := os.ReadFile(filepath.Join(dir, "tasks", task, "ledger.jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		grants += strings.Count(string(data), `"authorization":"x"`)
	}
	if grants != 1 {
		t.Errorf("%d ledgers grant x, want 1", grants)
	}
	if owner, err := os.ReadFile(filepath.Join(dir, "authorizations", "x")); err != nil || string(owner) != "v\n" {
		t.Errorf("authorizations/x: %q %v", owner, err)
	}
	b.Now = fixedClock
	if _, err := b.Budget("u"); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("budget of u: %v, want ErrNotAuthorized", err)
	}
	if got, err := b.Budget("v"); err != nil || got.Authorization != "x" {
		t.Errorf("budget of v: %+v %v", got, err)
	}
}

// The same process drops its *Slot without Release and collects garbage:
// the slot stays held, so a second Admit in the same live process is busy.
// Release through a kept handle still frees it.
func TestDroppedSlotSurvivesGC(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	before := heldFiles()
	s, err := b.Admit("cli")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("admitted to slot %d", s.Number())
	// The test process does not exit here, so at the end it closes the
	// dropped file itself, as an exit would. It finds the file through the
	// registry and keeps no reference of its own, which would hide the bug.
	t.Cleanup(func() {
		for f := range heldFiles() {
			if _, ok := before[f]; !ok {
				_ = f.Close()
				unhold(f)
			}
		}
	})
	s = nil
	_ = s
	for round := range 5 {
		collect()
		if _, err := b.Admit("service"); !errors.Is(err, ErrBusy) {
			t.Fatalf("round %d: a dropped live slot was admitted again after GC: %v", round, err)
		}
	}
	// A dropped slot cannot be released here; check that a kept one can,
	// in a fresh folder, and that the registry lets it go.
	b2 := initT(t, Settings{Slots: 1, MaxTurns: 1, MaxRevisions: 1})
	kept, err := b2.Admit("cli")
	if err != nil {
		t.Fatal(err)
	}
	keptFile := kept.f
	if err := kept.Release(); err != nil {
		t.Fatal(err)
	}
	collect()
	again, err := b2.Admit("service")
	if err != nil {
		t.Fatalf("after Release: %v", err)
	}
	againFile := again.f
	if err := again.Release(); err != nil {
		t.Fatal(err)
	}
	held.Lock()
	defer held.Unlock()
	for _, f := range []*os.File{keptFile, againFile} {
		if _, ok := held.files[f]; ok {
			t.Fatal("a released slot is still in the registry")
		}
	}
}

func heldFiles() map[*os.File]struct{} {
	held.Lock()
	defer held.Unlock()
	return maps.Clone(held.files)
}

// checkEvidence applies steps 3 and 4 of the evidence procedure in README.md
// to one task's ledger and returns the first problem it finds, or "".
func checkEvidence(dir, task string, events []Event) string {
	if len(events) == 0 || events[0].Event != "authorized" {
		return "the first event is not an authorization"
	}
	var grant *Limits
	rejected := map[Kind]bool{}
	for i, e := range events {
		switch e.Event {
		case "authorized":
			owner, err := os.ReadFile(filepath.Join(dir, "authorizations", e.Authorization))
			if err != nil || string(owner) != task+"\n" {
				return fmt.Sprintf("event %d: authorizations/%s does not name %s", i, e.Authorization, task)
			}
			grant, rejected = e.Limits, map[Kind]bool{}
		case "spent":
			if rejected[e.Kind] {
				return fmt.Sprintf("event %d: a %s was spent after a rejection without a renewal", i, e.Kind)
			}
			if e.Used > e.Limit || e.Limit != *grant.of(e.Kind) {
				return fmt.Sprintf("event %d: used %d, limit %d, grant %d", i, e.Used, e.Limit, *grant.of(e.Kind))
			}
		case "rejected":
			rejected[e.Kind] = true
		default:
			return fmt.Sprintf("event %d: unknown event %q", i, e.Event)
		}
	}
	return ""
}

// A rejection asks for a renewal only before the next spend of its own kind:
// more rejections and spends of the other kind under the same grant are
// valid evidence, and each renewal's authorization file is part of it.
func TestEvidenceAfterRenewal(t *testing.T) {
	b := initT(t, Settings{Slots: 1, MaxTurns: 3, MaxRevisions: 2})
	const task = "synthetic-renewed"
	authorize(t, b, "synthetic-first", task, 1, 1)
	if _, err := b.Spend(task, Turn); err != nil {
		t.Fatal(err)
	}
	for range 2 { // rejected twice under the same grant
		if _, err := b.Spend(task, Turn); !errors.Is(err, ErrExhausted) {
			t.Fatalf("want ErrExhausted, got %v", err)
		}
	}
	if _, err := b.Spend(task, Revision); err != nil { // the other kind is not exhausted
		t.Fatal(err)
	}
	authorize(t, b, "synthetic-renewal", task, 2, 1)
	if _, err := b.Spend(task, Turn); err != nil {
		t.Fatal(err)
	}
	events, err := b.Evidence(task)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Event+":"+string(e.Kind)+":"+e.Authorization)
	}
	want := []string{"authorized::synthetic-first", "spent:turn:synthetic-first", "rejected:turn:synthetic-first",
		"rejected:turn:synthetic-first", "spent:revision:synthetic-first", "authorized::synthetic-renewal", "spent:turn:synthetic-renewal"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("ledger:\n got  %v\n want %v", kinds, want)
	}
	if problem := checkEvidence(b.path(), task, events); problem != "" {
		t.Fatalf("valid evidence refused: %s", problem)
	}
	entries, _ := os.ReadDir(filepath.Join(b.path(), "authorizations"))
	if len(entries) != 2 {
		t.Errorf("authorizations: %d, want the first grant and the renewal", len(entries))
	}
	// Without the renewal, the turn spent after the rejection is refused.
	cut := slices.Delete(slices.Clone(events), 5, 6)
	if problem := checkEvidence(b.path(), task, cut); !strings.Contains(problem, "without a renewal") {
		t.Fatalf("a turn spent after a rejection without a renewal was accepted: %q", problem)
	}
	t.Logf("evidence %s: %v", task, kinds)
}
