package bounds

// The offline process harness. The test binary starts itself again as a
// helper process (BOUNDS_HELPER names the role), so that real, separate
// processes race for slots and spend budgets, exit, get cancelled and crash.
// Helpers talk JSON lines on stdout and take commands on stdin. They get
// only an allowlisted environment, an empty HOME, TMPDIR and working
// folder, and synthetic data. Nothing touches the network.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if role := os.Getenv("BOUNDS_HELPER"); role != "" {
		os.Exit(helperMain(role, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// helperEnv is the whole environment of a helper: nothing else is inherited.
func helperEnv(role, home, tmp, dir string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + tmp,
		"BOUNDS_DIR=" + dir,
		"BOUNDS_HELPER=" + role,
	}
}

func say(v map[string]any) {
	data, _ := json.Marshal(v)
	fmt.Println(string(data))
}

func helperMain(role string, args []string) int {
	switch role {
	case "linger":
		// A child of a slot holder, like an agent. It reports its environment
		// and then lives until it is killed.
		say(map[string]any{"event": "ready", "env": os.Environ()})
		os.Stdout.Close()
		time.Sleep(time.Hour)
		return 0
	case "env":
		b, err := Open(os.Getenv("BOUNDS_DIR"))
		if err != nil {
			say(map[string]any{"event": "error", "error": err.Error()})
			return 1
		}
		cwd, _ := os.Getwd()
		_, initErr := Init(os.Getenv("BOUNDS_DIR"), Settings{Slots: 5, MaxTurns: 1, MaxRevisions: 1})
		say(map[string]any{"event": "env", "env": os.Environ(), "settings": b.Settings(), "cwd": cwd,
			"init_other": fmt.Sprint(initErr), "mismatch": errors.Is(initErr, ErrSettingsMismatch)})
		return 0
	case "slot":
		return slotHelper(args[0])
	case "spend":
		return spendHelper(args[0], Kind(args[1]), args[2])
	case "authorize-fsize":
		return authorizeFsizeHelper(args[0], args[1])
	}
	say(map[string]any{"event": "error", "error": "unknown role " + role})
	return 2
}

// collect runs garbage collection and waits until the finalizers it queued
// have run, several times, so that an *os.File nobody references is closed
// by its finalizer before collect returns. It waits on a condition (a
// sentinel's finalizer), not on time.
func collect() {
	for range 5 {
		done := make(chan struct{})
		sentinel := new([64]byte) // above the tiny allocator's size, so its finalizer runs
		runtime.SetFinalizer(sentinel, func(*[64]byte) { close(done) })
		sentinel = nil
		_ = sentinel
		for ok := false; !ok; {
			runtime.GC()
			select {
			case <-done:
				ok = true
			default:
				runtime.Gosched()
			}
		}
	}
}

// slotHelper is a CLI or a service process. Commands on stdin: admit,
// release, drop (forget the slot without Release and collect garbage),
// child. SIGTERM cancels its work: it releases its slot and lives on. The
// end of stdin ends it without a release.
func slotHelper(holder string) int {
	b, err := Open(os.Getenv("BOUNDS_DIR"))
	if err != nil {
		say(map[string]any{"event": "error", "error": err.Error()})
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	commands := make(chan string)
	go func() {
		s := bufio.NewScanner(os.Stdin)
		for s.Scan() {
			commands <- s.Text()
		}
		close(commands)
	}()
	var slot *Slot
	say(map[string]any{"event": "ready", "pid": os.Getpid()})
	for {
		select {
		case <-ctx.Done():
			if slot != nil {
				_ = slot.Release()
				slot = nil
			}
			say(map[string]any{"event": "cancelled"})
			ctx = context.Background() // once
		case c, ok := <-commands:
			if !ok {
				return 0 // exits holding the slot, if any
			}
			switch c {
			case "admit":
				s, err := b.Admit(holder)
				switch {
				case err == nil:
					slot = s
					say(map[string]any{"event": "admitted", "slot": s.Number()})
				case errors.Is(err, ErrBusy):
					say(map[string]any{"event": "busy"})
				case errors.Is(err, ErrSlotChanged):
					say(map[string]any{"event": "changed", "error": err.Error()})
				case errors.Is(err, ErrSettingsChanged):
					say(map[string]any{"event": "settings", "error": err.Error()})
				default:
					say(map[string]any{"event": "error", "error": err.Error()})
				}
			case "release":
				_ = slot.Release()
				slot = nil
				say(map[string]any{"event": "released"})
			case "drop":
				// Like a CLI that read Number() and relies on its exit.
				slot = nil
				collect()
				say(map[string]any{"event": "dropped"})
			case "child":
				child := exec.Command(os.Args[0])
				child.Env = helperEnv("linger", os.Getenv("HOME"), os.Getenv("TMPDIR"), os.Getenv("BOUNDS_DIR"))
				out, err := child.StdoutPipe()
				if err == nil {
					err = child.Start()
				}
				if err != nil {
					say(map[string]any{"event": "error", "error": err.Error()})
					continue
				}
				var ready struct{ Env []string }
				line, _ := bufio.NewReader(out).ReadBytes('\n')
				_ = json.Unmarshal(line, &ready)
				out.Close()
				say(map[string]any{"event": "child", "pid": child.Process.Pid, "env": ready.Env})
			}
		}
	}
}

// spendHelper waits for "go" on stdin, then spends n units of kind, reports
// it, and lives until stdin ends.
func spendHelper(task string, kind Kind, n string) int {
	b, err := Open(os.Getenv("BOUNDS_DIR"))
	if err != nil {
		say(map[string]any{"event": "error", "error": err.Error()})
		return 1
	}
	count, _ := strconv.Atoi(n)
	say(map[string]any{"event": "ready"})
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	ok, rejected := 0, 0
	for range count {
		_, err := b.Spend(task, kind)
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrExhausted):
			rejected++
		default:
			say(map[string]any{"event": "error", "error": err.Error()})
			return 1
		}
	}
	say(map[string]any{"event": "spent", "ok": ok, "rejected": rejected})
	// It stays alive until stdin ends, so a test can kill it after the spend.
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// world is one isolated set of folders for helpers.
type world struct {
	t                    *testing.T
	root, dir, home, tmp string
	work                 string
	b                    *Bounds
	procs                []*proc
}

func newWorld(t *testing.T, s Settings) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{t: t, root: root, dir: filepath.Join(root, "bounds"), home: filepath.Join(root, "home"),
		tmp: filepath.Join(root, "tmp"), work: filepath.Join(root, "work")}
	for _, d := range []string{w.home, w.tmp, w.work} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	b, err := Init(w.dir, s)
	if err != nil {
		t.Fatal(err)
	}
	b.Now = fixedClock
	w.b = b
	t.Cleanup(func() {
		_ = b.Close()
		for _, p := range w.procs {
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	})
	return w
}

type proc struct {
	t     *testing.T
	name  string
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan map[string]any
	done  chan error // gets the exit after stdout ends
}

func (w *world) start(role string, args ...string) *proc {
	w.t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = helperEnv(role, w.home, w.tmp, w.dir)
	cmd.Dir = w.work
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	p := &proc{t: w.t, name: role + strings.Join(args, " "), cmd: cmd, in: in, lines: make(chan map[string]any, 16), done: make(chan error, 1)}
	go func() {
		s := bufio.NewScanner(out)
		for s.Scan() {
			var m map[string]any
			if err := json.Unmarshal(s.Bytes(), &m); err != nil {
				m = map[string]any{"event": "garbage", "line": s.Text()}
			}
			p.lines <- m
		}
		close(p.lines)
		p.done <- cmd.Wait()
	}()
	w.procs = append(w.procs, p)
	return p
}

func (p *proc) send(line string) {
	p.t.Helper()
	if _, err := io.WriteString(p.in, line+"\n"); err != nil {
		p.t.Fatalf("%s: %v", p.name, err)
	}
}

// next waits for the next line of the helper.
func (p *proc) next() map[string]any {
	p.t.Helper()
	select {
	case m, ok := <-p.lines:
		if !ok {
			p.t.Fatalf("%s ended without a line", p.name)
		}
		return m
	case <-time.After(30 * time.Second):
		p.t.Fatalf("%s said nothing within 30 seconds", p.name)
	}
	return nil
}

func (p *proc) expect(event string) map[string]any {
	p.t.Helper()
	m := p.next()
	if m["event"] != event {
		p.t.Fatalf("%s: want %q, got %v", p.name, event, m)
	}
	return m
}

// exit closes stdin and waits until the helper is gone.
func (p *proc) exit() error {
	p.t.Helper()
	p.in.Close()
	return p.wait()
}

func (p *proc) wait() error {
	p.t.Helper()
	for range p.lines {
	}
	select {
	case err := <-p.done:
		p.done <- err
		return err
	case <-time.After(30 * time.Second):
		p.t.Fatalf("%s did not end within 30 seconds", p.name)
	}
	return nil
}

// holder starts a slot helper and waits until it is ready.
func (w *world) holder(name string) *proc {
	p := w.start("slot", name)
	p.expect("ready")
	return p
}

// admit asks a new helper for a slot and returns it with what it got.
func (w *world) admit(name string) (*proc, string) {
	p := w.holder(name)
	p.send("admit")
	return p, p.next()["event"].(string)
}

var allowed = regexp.MustCompile(`^(settings\.(json|ref|sum)|slots|slots/\d+\.(lock|ref|json)|authorizations|authorizations/[a-z0-9._-]+|tasks|tasks/[a-z0-9._-]+|tasks/[a-z0-9._-]+/(budget\.json|ledger\.jsonl))$`)

// checkWrites proves the write boundary: helpers left HOME, TMPDIR and their
// working folder empty, and the bounds folder holds only its own files.
func (w *world) checkWrites() {
	w.t.Helper()
	for _, d := range []string{w.home, w.tmp, w.work} {
		entries, err := os.ReadDir(d)
		if err != nil || len(entries) != 0 {
			w.t.Errorf("%s: want empty, got %v %v", d, entries, err)
		}
	}
	top, _ := os.ReadDir(w.root)
	if len(top) != 4 {
		t := []string{}
		for _, e := range top {
			t = append(t, e.Name())
		}
		w.t.Errorf("outside the folders of the world: %v", t)
	}
	_ = filepath.WalkDir(w.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == w.dir {
			return err
		}
		rel, _ := filepath.Rel(w.dir, path)
		if !allowed.MatchString(rel) {
			w.t.Errorf("unexpected file in the bounds folder: %s", rel)
		}
		return nil
	})
}

// authorizeFsizeHelper authorizes id for task while the process may write
// files of 1 byte at most, so writing the task into authorizations/<id>
// fails after the file is created. It reports that error, then lifts the
// limit and authorizes the same ID again.
func authorizeFsizeHelper(id, task string) int {
	b, err := Open(os.Getenv("BOUNDS_DIR"))
	if err != nil {
		say(map[string]any{"event": "error", "error": err.Error()})
		return 1
	}
	a := Authorization{ID: id, Task: task, By: "owner (synthetic)", Limits: Limits{Turns: 1, Revisions: 1}}
	signal.Ignore(syscall.SIGXFSZ) // a write past the limit fails with EFBIG
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		say(map[string]any{"event": "error", "error": err.Error()})
		return 1
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 1, Max: old.Max}); err != nil {
		say(map[string]any{"event": "error", "error": err.Error()})
		return 1
	}
	_, limited := b.Authorize(a)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		say(map[string]any{"event": "error", "error": err.Error()})
		return 1
	}
	_, again := b.Authorize(a)
	say(map[string]any{"event": "authorized", "limited": fmt.Sprint(limited), "efbig": errors.Is(limited, syscall.EFBIG),
		"again": fmt.Sprint(again), "used": errors.Is(again, ErrAuthorizationUsed)})
	return 0
}
