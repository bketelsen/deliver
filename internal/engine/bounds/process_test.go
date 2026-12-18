package bounds

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

var one = Settings{Slots: 1, MaxTurns: 10, MaxRevisions: 3}

// Acceptance 1: a CLI and a service process race for one shared slot.
func TestRaceForOneSlot(t *testing.T) {
	w := newWorld(t, one)
	wins := map[string]int{}
	for round := range 20 {
		cli, service := w.holder("cli"), w.holder("service")
		var wg sync.WaitGroup
		for _, p := range []*proc{cli, service} {
			wg.Add(1)
			go func() { defer wg.Done(); p.send("admit") }()
		}
		wg.Wait()
		got := map[string]string{"cli": cli.next()["event"].(string), "service": service.next()["event"].(string)}
		results := []string{got["cli"], got["service"]}
		slices.Sort(results)
		if !slices.Equal(results, []string{"admitted", "busy"}) {
			t.Fatalf("round %d: want one admitted and one busy, got %v", round, got)
		}
		for name, r := range got {
			if r == "admitted" {
				wins[name]++
			}
		}
		// Both end; the winner's exit frees the slot for the next round.
		if err := cli.exit(); err != nil {
			t.Fatal(err)
		}
		if err := service.exit(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("wins over 20 rounds: %v", wins)
	w.checkWrites()
}

func TestReleaseAfterExit(t *testing.T) {
	w := newWorld(t, one)
	first, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("first: %s", got)
	}
	second, got := w.admit("service")
	if got != "busy" {
		t.Fatalf("second while the first lives: %s", got)
	}
	if err := first.exit(); err != nil {
		t.Fatal(err)
	}
	second.send("admit")
	second.expect("admitted")
	w.checkWrites()
}

// Cancellation frees the slot while the cancelled process still lives.
func TestReleaseAfterCancellation(t *testing.T) {
	w := newWorld(t, one)
	first, got := w.admit("service")
	if got != "admitted" {
		t.Fatalf("first: %s", got)
	}
	if err := first.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	first.expect("cancelled")
	if err := syscall.Kill(first.cmd.Process.Pid, 0); err != nil {
		t.Fatalf("the cancelled process should still live: %v", err)
	}
	second, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("after cancellation: %s", got)
	}
	first.send("admit")
	first.expect("busy") // the cancelled process does not get its slot back
	_ = second
	w.checkWrites()
}

func TestReleaseAfterCrash(t *testing.T) {
	w := newWorld(t, one)
	first, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("first: %s", got)
	}
	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := first.wait(); err == nil {
		t.Fatal("a killed helper should not exit cleanly")
	}
	// The history still names the dead holder; that does not matter.
	if data, _ := os.ReadFile(filepath.Join(w.dir, "slots", "0.json")); !strings.Contains(string(data), `"holder": "cli"`) {
		t.Fatalf("the slot history should still name the dead holder: %q", data)
	}
	_, got = w.admit("service")
	if got != "admitted" {
		t.Fatalf("after a crash: %s", got)
	}
	w.checkWrites()
}

// A live slot is never stolen: not when its file names a dead process, not
// when its holder is stopped, and not by any number of tries.
func TestNoStealingALiveSlot(t *testing.T) {
	w := newWorld(t, one)
	holder, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("holder: %s", got)
	}
	// What the history says does not matter: it is never read. (The lock
	// file holds only the token of Init, which says nothing of a holder.)
	if err := os.WriteFile(filepath.Join(w.dir, "slots", "0.json"), []byte(`{"holder":"ghost","pid":999999999}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := holder.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.cmd.Process.Signal(syscall.SIGCONT) }()
	thief := w.holder("service")
	for range 10 {
		thief.send("admit")
		thief.expect("busy")
	}
	if _, err := w.b.Admit("test"); !errors.Is(err, ErrBusy) {
		t.Fatalf("in-process admit: want ErrBusy, got %v", err)
	}
	if err := holder.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	holder.send("release")
	holder.expect("released")
	thief.send("admit")
	thief.expect("admitted")
	w.checkWrites()
}

// A holder that drops its *Slot without Release and collects garbage keeps
// the slot until it exits: the package keeps the file open, so no finalizer
// drops the flock while the process still works.
func TestDroppedSlotHeldUntilExit(t *testing.T) {
	w := newWorld(t, one)
	holder, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("holder: %s", got)
	}
	contender := w.holder("service")
	for round := range 5 {
		holder.send("drop")
		holder.expect("dropped")
		contender.send("admit")
		if got := contender.next()["event"]; got != "busy" {
			t.Fatalf("round %d: a live holder that dropped its handle lost the slot: %v", round, got)
		}
	}
	if err := holder.exit(); err != nil {
		t.Fatal(err)
	}
	contender.send("admit")
	contender.expect("admitted")
	w.checkWrites()
}

// Inherited settings and credential isolation: a helper takes the folder's
// settings, cannot replace them, and sees none of the parent's credentials.
// A child of a slot holder (like an agent) inherits neither the
// credentials nor the slot.
func TestInheritedSettingsAndCredentials(t *testing.T) {
	const synthetic = "synthetic-credential-not-a-secret"
	credentials := []string{"GH_TOKEN", "GITHUB_TOKEN", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "SSH_AUTH_SOCK"}
	for _, name := range credentials {
		t.Setenv(name, synthetic)
	}
	w := newWorld(t, one)
	checkEnv := func(who string, env []any) {
		t.Helper()
		var names []string
		for _, kv := range env {
			s := kv.(string)
			if strings.Contains(s, synthetic) {
				t.Errorf("%s inherited a credential: %s", who, s)
			}
			names = append(names, strings.SplitN(s, "=", 2)[0])
		}
		slices.Sort(names)
		if want := []string{"BOUNDS_DIR", "BOUNDS_HELPER", "HOME", "PATH", "TMPDIR"}; !slices.Equal(names, want) {
			t.Errorf("%s: environment %v, want only %v", who, names, want)
		}
	}

	p := w.start("env")
	m := p.expect("env")
	checkEnv("helper", m["env"].([]any))
	s := m["settings"].(map[string]any)
	if s["slots"] != 1.0 || s["max_turns"] != 10.0 || s["max_revisions"] != 3.0 {
		t.Errorf("the helper should inherit the folder's settings: %v", s)
	}
	if m["mismatch"] != true {
		t.Errorf("a helper must not replace the settings: %v", m["init_other"])
	}
	if m["cwd"] != w.work {
		t.Errorf("cwd: %v", m["cwd"])
	}
	if err := p.wait(); err != nil {
		t.Fatal(err)
	}

	holder, got := w.admit("service")
	if got != "admitted" {
		t.Fatalf("holder: %s", got)
	}
	holder.send("child")
	c := holder.expect("child")
	checkEnv("child of the holder", c["env"].([]any))
	pid := int(c["pid"].(float64))
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	// The child holds no descriptor of the slot file.
	slotFile := filepath.Join(w.dir, "slots", "0.lock")
	fds, err := os.ReadDir(filepath.Join("/proc", itoa(pid), "fd"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if target, _ := os.Readlink(filepath.Join("/proc", itoa(pid), "fd", fd.Name())); target == slotFile {
			t.Fatalf("the child inherited the slot as descriptor %s", fd.Name())
		}
	}
	// The holder crashes; its child lives on and must not keep the slot.
	if err := holder.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.wait()
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the child should still live: %v", err)
	}
	_, got = w.admit("cli")
	if got != "admitted" {
		t.Fatalf("a living child kept the slot: %s", got)
	}
	w.checkWrites()
}

// Acceptance 2, across processes: every count is on disk, so a new process
// continues it, and excess work is refused until a new authorization.
func TestBudgetAcrossRestarts(t *testing.T) {
	w := newWorld(t, one)
	if _, err := w.b.Authorize(Authorization{ID: "auth-1", Task: "task-a", By: "owner (synthetic)", Limits: Limits{Turns: 5, Revisions: 2}}); err != nil {
		t.Fatal(err)
	}
	spend := func(kind Kind, n string) (ok, rejected float64) {
		t.Helper()
		p := w.start("spend", "task-a", string(kind), n)
		p.expect("ready")
		p.send("go")
		m := p.expect("spent")
		if err := p.exit(); err != nil {
			t.Fatal(err)
		}
		return m["ok"].(float64), m["rejected"].(float64)
	}
	if ok, rej := spend(Turn, "3"); ok != 3 || rej != 0 {
		t.Fatalf("first process: ok %v rejected %v", ok, rej)
	}
	if ok, rej := spend(Turn, "5"); ok != 2 || rej != 3 {
		t.Fatalf("second process, after a restart: ok %v rejected %v", ok, rej)
	}
	if ok, rej := spend(Revision, "3"); ok != 2 || rej != 1 {
		t.Fatalf("revisions: ok %v rejected %v", ok, rej)
	}
	// The same authorization cannot renew the budget.
	if _, err := w.b.Authorize(Authorization{ID: "auth-1", Task: "task-a", By: "owner (synthetic)", Limits: Limits{Turns: 5, Revisions: 2}}); !errors.Is(err, ErrAuthorizationUsed) {
		t.Fatalf("reused authorization: %v", err)
	}
	if ok, rej := spend(Turn, "1"); ok != 0 || rej != 1 {
		t.Fatalf("after a refused renewal: ok %v rejected %v", ok, rej)
	}
	// A new authorization does.
	if _, err := w.b.Authorize(Authorization{ID: "auth-2", Task: "task-a", By: "owner (synthetic)", Limits: Limits{Turns: 1, Revisions: 1}}); err != nil {
		t.Fatal(err)
	}
	if ok, rej := spend(Turn, "2"); ok != 1 || rej != 1 {
		t.Fatalf("after a new authorization: ok %v rejected %v", ok, rej)
	}
	w.checkWrites()
}

// A crash after a spend keeps the spend: the next process sees it.
func TestSpendSurvivesCrash(t *testing.T) {
	w := newWorld(t, one)
	if _, err := w.b.Authorize(Authorization{ID: "auth-c", Task: "task-c", By: "owner (synthetic)", Limits: Limits{Turns: 2, Revisions: 1}}); err != nil {
		t.Fatal(err)
	}
	p := w.start("spend", "task-c", "turn", "1")
	p.expect("ready")
	p.send("go")
	if m := p.expect("spent"); m["ok"] != 1.0 {
		t.Fatalf("spend: %v", m)
	}
	// The helper waits for the end of stdin, so only the kill ends it.
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := p.wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("want an end by SIGKILL, got %v", err)
	}
	b, err := Open(w.dir) // a restart
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if got, err := b.Budget("task-c"); err != nil || got.Used.Turns != 1 {
		t.Fatalf("after a crash: %+v %v", got, err)
	}
	w.checkWrites()
}

// Processes that spend at the same time never spend more than the limit.
func TestConcurrentSpendsStayWithinTheLimit(t *testing.T) {
	w := newWorld(t, one)
	if _, err := w.b.Authorize(Authorization{ID: "auth-p", Task: "task-p", By: "owner (synthetic)", Limits: Limits{Turns: 10, Revisions: 1}}); err != nil {
		t.Fatal(err)
	}
	var ps []*proc
	for range 3 {
		p := w.start("spend", "task-p", "turn", "10")
		p.expect("ready")
		ps = append(ps, p)
	}
	for _, p := range ps {
		p.send("go")
	}
	var ok, rejected float64
	for _, p := range ps {
		m := p.expect("spent")
		ok += m["ok"].(float64)
		rejected += m["rejected"].(float64)
		if err := p.exit(); err != nil {
			t.Fatal(err)
		}
	}
	if ok != 10 || rejected != 20 {
		t.Fatalf("ok %v rejected %v, want 10 and 20", ok, rejected)
	}
	events, err := w.b.Evidence("task-p")
	if err != nil {
		t.Fatal(err)
	}
	var used []int
	for _, e := range events {
		if e.Event == "spent" {
			used = append(used, e.Used)
		}
	}
	if !slices.Equal(used, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
		t.Fatalf("spends in the ledger: %v", used)
	}
	w.checkWrites()
}

// isLocked reports whether some process holds the flock of the file at path.
func isLocked(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	return false
}

// A live slot file that is renamed away, and then replaced by a new file at
// its name, admits nobody: not a new process, not a reopened folder, not
// after Init again, and not after the holder is gone. Putting the original
// back restores admission.
func TestReplacedLockWhileHeld(t *testing.T) {
	w := newWorld(t, one)
	holder, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("holder: %s", got)
	}
	slotFile := filepath.Join(w.dir, "slots", "0.lock")
	moved := filepath.Join(t.TempDir(), "moved.lock")
	if err := os.Rename(slotFile, moved); err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		t.Helper()
		p := w.holder("service")
		p.send("admit")
		if m := p.next(); m["event"] != "changed" {
			t.Fatalf("%s: a new process got %v", when, m)
		}
		if err := p.exit(); err != nil {
			t.Fatal(err)
		}
		if _, err := w.b.Admit("test"); !errors.Is(err, ErrSlotChanged) {
			t.Fatalf("%s: the open folder: %v", when, err)
		}
		r, err := Open(w.dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := r.Admit("test"); !errors.Is(err, ErrSlotChanged) {
			t.Fatalf("%s: a reopened folder: %v", when, err)
		}
		i, err := Init(w.dir, one)
		if err != nil {
			t.Fatal(err)
		}
		defer i.Close()
		if _, err := i.Admit("test"); !errors.Is(err, ErrSlotChanged) {
			t.Fatalf("%s: after Init again: %v", when, err)
		}
	}

	refused("renamed away")
	if _, err := os.Lstat(slotFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a slot file was created again: %v", err)
	}
	if err := os.WriteFile(slotFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refused("replaced")
	if !isLocked(t, moved) {
		t.Fatal("the holder should still hold the original file")
	}
	if isLocked(t, slotFile) {
		t.Fatal("nobody may hold the replacement")
	}
	if err := holder.exit(); err != nil {
		t.Fatal(err)
	}
	refused("replaced, without a holder")

	if err := os.Remove(slotFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, slotFile); err != nil {
		t.Fatal(err)
	}
	if _, got := w.admit("service"); got != "admitted" {
		t.Fatalf("with the original back: %s", got)
	}
	w.checkWrites()
}

// Release writes nothing: a hard link that the slot file got after Admit, and
// the file moved out of the folder after Admit, keep their content.
func TestReleaseKeepsLateNamesIntact(t *testing.T) {
	w := newWorld(t, one)
	outside := t.TempDir()
	slotFile := filepath.Join(w.dir, "slots", "0.lock")
	data, err := os.ReadFile(slotFile)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	check := func(path string) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != content {
			t.Fatalf("%s changed: %q %v", path, data, err)
		}
	}

	// A late hard link.
	holder, got := w.admit("cli")
	if got != "admitted" {
		t.Fatalf("holder: %s", got)
	}
	linked := filepath.Join(outside, "linked")
	if err := os.Link(slotFile, linked); err != nil {
		t.Fatal(err)
	}
	holder.send("release")
	holder.expect("released")
	check(linked)
	check(slotFile)
	p := w.holder("service")
	p.send("admit")
	if m := p.next(); m["event"] != "error" || !strings.Contains(m["error"].(string), "hard link") {
		t.Fatalf("admit with a second name: %v", m)
	}
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := holder.exit(); err != nil {
		t.Fatal(err)
	}

	// A late move out of the folder.
	p.send("admit")
	p.expect("admitted")
	moved := filepath.Join(outside, "moved")
	if err := os.Rename(slotFile, moved); err != nil {
		t.Fatal(err)
	}
	p.send("release")
	p.expect("released")
	check(moved)
	if _, err := w.b.Admit("test"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("admit after the move: %v", err)
	}
	w.checkWrites()
}

// A failure while the task is written into authorizations/<id>, after the
// file was created, leaves the ID used up: the same ID is refused after the
// cause is gone, in the same process and in another one, and the task has
// no grant. A new ID works.
func TestFailedOwnerWriteUsesTheID(t *testing.T) {
	w := newWorld(t, one)
	p := w.start("authorize-fsize", "a1", "t")
	m := p.expect("authorized")
	if m["efbig"] != true {
		t.Fatalf("the owner write should fail with EFBIG: %v", m)
	}
	if m["used"] != true {
		t.Fatalf("the same ID after the limit is lifted: %v", m)
	}
	if err := p.wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(w.dir, "authorizations", "a1")); err != nil {
		t.Fatalf("the reservation was removed: %v", err)
	}
	if _, err := w.b.Authorize(Authorization{ID: "a1", Task: "t", By: "owner (synthetic)", Limits: Limits{Turns: 1, Revisions: 1}}); !errors.Is(err, ErrAuthorizationUsed) {
		t.Fatalf("the same ID in another process: %v", err)
	}
	if _, err := w.b.Spend("t", Turn); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("spend without a grant: %v", err)
	}
	if _, err := w.b.Authorize(Authorization{ID: "a2", Task: "t", By: "owner (synthetic)", Limits: Limits{Turns: 1, Revisions: 1}}); err != nil {
		t.Fatalf("a new ID: %v", err)
	}
	if _, err := w.b.Spend("t", Turn); err != nil {
		t.Fatalf("spend after a new ID: %v", err)
	}
	w.checkWrites()
}

// Settings lost while a live process holds the only slot: settings.ref
// proves that Init completed, so neither Init, with the same or with more
// slots, nor Admit treats the folder as new, even when slots/ is gone too.
// Nothing is provisioned, and no second holder is admitted. Once the files
// are back, the live holder still keeps its slot. (A crash before the first
// commit, which leaves no settings.ref, is TestInitAfterCrashBeforeCommit.)
func TestLostSettingsKeepALiveSlot(t *testing.T) {
	for _, alsoSlots := range []bool{false, true} {
		t.Run(map[bool]string{false: "settings", true: "settings_and_slots"}[alsoSlots], func(t *testing.T) {
			w := newWorld(t, one)
			holder, got := w.admit("cli")
			if got != "admitted" {
				t.Fatalf("holder: %s", got)
			}
			aside := t.TempDir()
			moves := [][2]string{{filepath.Join(w.dir, "settings.json"), filepath.Join(aside, "settings.json")}}
			if alsoSlots {
				moves = append(moves, [2]string{filepath.Join(w.dir, "slots"), filepath.Join(aside, "slots")})
			}
			for _, m := range moves {
				if err := os.Rename(m[0], m[1]); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshot(t, w.dir)
			for _, s := range []Settings{one, {Slots: 2, MaxTurns: one.MaxTurns, MaxRevisions: one.MaxRevisions}} {
				if b, err := Init(w.dir, s); !errors.Is(err, ErrSettingsChanged) {
					if b != nil {
						b.Close()
					}
					t.Fatalf("Init %+v after the settings were lost: %v, want ErrSettingsChanged", s, err)
				}
			}
			if b, err := Open(w.dir); !errors.Is(err, ErrSettingsChanged) {
				if b != nil {
					b.Close()
				}
				t.Fatalf("Open after the settings were lost: %v", err)
			}
			if s, err := w.b.Admit("test"); !errors.Is(err, ErrSettingsChanged) {
				if s != nil {
					s.Release()
				}
				t.Fatalf("in-process admit after the settings were lost: %v", err)
			}
			if after := snapshot(t, w.dir); !maps.Equal(before, after) {
				t.Fatalf("the folder changed:\nbefore %v\nafter  %v", before, after)
			}
			for _, m := range moves {
				if err := os.Rename(m[1], m[0]); err != nil {
					t.Fatal(err)
				}
			}
			thief := w.holder("service")
			thief.send("admit")
			thief.expect("busy")
			holder.send("release")
			holder.expect("released")
			thief.send("admit")
			thief.expect("admitted")
			w.checkWrites()
		})
	}
}
