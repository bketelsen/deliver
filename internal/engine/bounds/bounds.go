// Package bounds limits unattended work: how many runs may work at the same
// time (admission to slots), and how many agent turns and revisions one task
// may spend before a person authorizes more (budgets).
//
// It is a pilot. Nothing in the engine or the command line calls it yet. Its
// only state is one folder, shared by every process that uses it, for example
// the command line and a service:
//
//	settings.json                  the limits and the slot files' inodes and tokens, written once by Init
//	settings.sum                   the SHA-256 of the content of settings.json, written by Init before it commits settings.json
//	settings.ref                   a second name of settings.json, made by Init after it commits settings.json: the proof that Init completed
//	slots/<n>.lock                 one file per slot, created by Init, holding its random token; a holder keeps an exclusive flock
//	slots/<n>.ref                  a second name of slots/<n>.lock, made by Init, that keeps its inode in use
//	slots/<n>.json                 history for people: the last process admitted to the slot
//	authorizations/<id>            one file per authorization ID ever reserved; holds the task
//	tasks/<task>/ledger.jsonl      every authorization, spend and rejection, append only
//	tasks/<task>/budget.json       a snapshot of the ledger: the grant in force and what was spent
//
// The ledger is the record. An authorization or a spend counts once its event
// is in the ledger; budget.json follows it and must agree with it.
//
// The package reads no environment variable and writes nothing outside this
// folder. It opens the folder once and reaches every file from that open
// folder, one name at a time, without following a symbolic link. Init, and
// Authorize from its scan of the ledgers to its grant, hold an exclusive
// flock on the folder itself, and a call on a task holds one on
// the task's folder, and checks before and after it writes the ledger that
// the folder and the ledger are still those it read. See
// README.md in this folder for the contract and the evidence procedure.
package bounds

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

// The hard caps. Settings above them are refused, so no setting is unbounded.
const (
	CapSlots     = 64
	CapTurns     = 1000
	CapRevisions = 100
	// MaxBy is the most bytes the By of an authorization may hold. With it,
	// every file the package writes stays far below maxJSON, whatever JSON
	// escaping does to By.
	MaxBy = 256
)

// maxJSON is the most bytes the package reads from settings.json or
// budget.json. A larger file is an error, never a silently cut one.
const maxJSON = 1 << 16

var (
	// ErrBusy means that every slot is held by a live process.
	ErrBusy = errors.New("bounds: every slot is taken; wait for a run to end, then try again")
	// ErrNotAuthorized means that the task has no authorization.
	ErrNotAuthorized = errors.New("bounds: the task has no authorization; a person must authorize it first")
	// ErrExhausted means that the task spent its whole budget of one kind.
	ErrExhausted = errors.New("bounds: the budget of the task is spent; a person must authorize it again with a new authorization ID")
	// ErrAuthorizationUsed means that the authorization ID was granted before.
	ErrAuthorizationUsed = errors.New("bounds: the authorization ID was used before; each authorization needs a new ID")
	// ErrSettingsMismatch means that Init got other settings than the folder holds.
	ErrSettingsMismatch = errors.New("bounds: the folder holds other settings; processes inherit the settings of the folder")
	// ErrNotInitialized means that the folder has no settings.json.
	ErrNotInitialized = errors.New("bounds: the folder has no settings; run Init first")
	// ErrUnsafePath means that a path in the folder is a symbolic link, a
	// file with more than one name, or not a plain file or folder, so the
	// package refuses to use it.
	ErrUnsafePath = errors.New("bounds: refusing a symbolic link, a hard link or a file that is not a plain file or folder")
	// ErrCorrupt means that the state of a task does not hold together: the
	// ledger, budget.json and the authorization files disagree, or a field is
	// out of range. Nothing is spent or changed until a person repairs it.
	ErrCorrupt = errors.New("bounds: the state of the task does not hold together; a person must check its folder before it spends more")
	// ErrSlotChanged means that a slot file is missing or is not the file
	// that Init created. A live run may still hold the original, so Admit
	// admits nobody until a person stops every run and puts the original
	// files back or starts a new folder.
	ErrSlotChanged = errors.New("bounds: a slot file is missing or is not the one Init created; stop every run, then restore the slot files or Init a new folder")
	// ErrSettingsChanged means that settings.json is missing, or is not the
	// file that settings.ref names, after an Init completed. A live run may
	// hold a slot that the lost settings described, so neither Init nor
	// Admit goes on until a person stops every run and gives settings.ref
	// its second name settings.json again, or starts a new folder.
	ErrSettingsChanged = errors.New("bounds: settings.json is missing or is not the file Init committed (settings.ref); stop every run, then restore settings.json as a second name of settings.ref or Init a new folder")
	// ErrLedgerBusy means that a ledger ends in a line that another call is
	// still writing, so Authorize cannot tell yet whether it grants the ID.
	// Nothing was written. Try again.
	ErrLedgerBusy = errors.New("bounds: another call is writing a ledger; nothing was granted, try again")
)

// Settings are the limits of one folder. Every value is from 1 to its cap.
type Settings struct {
	Slots        int `json:"slots"`         // runs that may work at the same time
	MaxTurns     int `json:"max_turns"`     // the most turns one authorization may grant
	MaxRevisions int `json:"max_revisions"` // the most revisions one authorization may grant
}

func (s Settings) check() error {
	for _, v := range []struct {
		name     string
		val, cap int
	}{{"slots", s.Slots, CapSlots}, {"max_turns", s.MaxTurns, CapTurns}, {"max_revisions", s.MaxRevisions, CapRevisions}} {
		if v.val < 1 || v.val > v.cap {
			return fmt.Errorf("bounds: %s must be from 1 to %d, not %d", v.name, v.cap, v.val)
		}
	}
	return nil
}

func (s Settings) checkLimits(l Limits) error {
	if l.Turns < 1 || l.Turns > s.MaxTurns {
		return fmt.Errorf("bounds: turns must be from 1 to %d, not %d", s.MaxTurns, l.Turns)
	}
	if l.Revisions < 1 || l.Revisions > s.MaxRevisions {
		return fmt.Errorf("bounds: revisions must be from 1 to %d, not %d", s.MaxRevisions, l.Revisions)
	}
	return nil
}

// settingsFile is the content of settings.json: the settings, and the inode
// and the token of each slot file that Init created, by slot number.
type settingsFile struct {
	Settings
	SlotInodes []uint64 `json:"slot_inodes"`
	SlotTokens []string `json:"slot_tokens"`
}

// tokenPattern is the form of a slot token: 16 random bytes in hex. Init
// writes the token, and a newline, into the slot file it creates, and records
// it in settings.json. The token is a second identity besides the inode
// number: a file that got a freed number does not hold it.
var tokenPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

const tokenLen = 32

// Bounds is an open folder. It keeps the folder open, so renaming or
// replacing the folder's path later does not move its writes. Close it when
// done.
type Bounds struct {
	root       *os.File
	settings   Settings
	settingsID fileID // the settings.json that the Bounds read, without its size
	// settingsSum is the SHA-256 of the settings.json that the Bounds read,
	// in hex. settings.sum must hold it.
	settingsSum string
	slotInodes  []uint64
	slotTokens  []string
	// Now gives the time of the ledger's events. Tests replace it.
	Now func() time.Time
	// afterAppend, if set, runs after an event is appended and before it is
	// checked again. Only tests set it.
	afterAppend func()
}

// Init creates the folder with its settings and its slot files, or opens it
// if it holds the same settings. Different settings are refused with
// ErrSettingsMismatch: the first Init decides, and every later process
// inherits. Init calls run one after the other under a flock on the folder,
// so only the Init that writes settings.json creates slot files; a later
// Init or Open never creates one again.
//
// Init first writes settings.sum, the SHA-256 of the content of
// settings.json, in a file of its own. It then commits settings.json, then
// gives it the second name settings.ref.
// settings.ref is the proof that an Init completed: while it exists, a
// missing settings.json is ErrSettingsChanged, never a new folder. Admit
// requires both names, so no slot is ever held before settings.ref exists.
// A folder without either name has never admitted anyone, and Init takes the
// slot files that an Init which crashed before its commit left.
func Init(dir string, s Settings) (*Bounds, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	root, err := openRoot(dir, true)
	if err != nil {
		return nil, err
	}
	b, err := initRoot(root, s)
	if err != nil {
		root.Close()
		return nil, err
	}
	return b, nil
}

func initRoot(root *os.File, s Settings) (*Bounds, error) {
	// One Init at a time: the one that finds no settings under the lock
	// creates the slot files and the settings; the others find its settings.
	unlock, err := lockDir(root)
	if err != nil {
		return nil, err
	}
	defer unlock()
	b, err := openSettings(root)
	if errors.Is(err, ErrNotInitialized) {
		// Neither settings.json nor settings.ref: no Init completed here.
		if b, err = provision(root, s); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	// Completes an Init that crashed between settings.json and settings.ref.
	if err := commitRef(root, b.settingsID, b.settingsSum); err != nil {
		return nil, err
	}
	if b.settings != s {
		return nil, fmt.Errorf("%w: it holds %+v, not %+v", ErrSettingsMismatch, b.settings, s)
	}
	return b, nil
}

// provision creates the slot files and commits settings.json. Call it under
// the Init lock, only when neither settings.json nor settings.ref exists.
func provision(root *os.File, s Settings) (*Bounds, error) {
	inodes, tokens, err := provisionSlots(root, s.Slots)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(settingsFile{Settings: s, SlotInodes: inodes, SlotTokens: tokens}, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	// The commitment to the content, in a file of its own, written before
	// settings.json exists: an edit of settings.json in place, which keeps
	// its inode and both its names, no longer matches it.
	if err := writeJSON(root, "settings.sum", sumFile{SHA256: digest(data)}); err != nil {
		return nil, err
	}
	tmp, err := writeTemp(root, "settings.json", data)
	if err != nil {
		return nil, err
	}
	// A hard link is created only if the name is free, and the file it
	// links is complete and never written again.
	err = linkat(root, tmp, "settings.json")
	_ = syscall.Unlinkat(fd(root), tmp)
	if err != nil {
		return nil, err
	}
	if err := root.Sync(); err != nil {
		return nil, err
	}
	return openSettings(root)
}

// commitRef gives settings.json its second name settings.ref if it has none
// yet, and then checks both names with checkSettings. Call it under the Init
// lock. A settings.json with another name, a settings.ref that is another
// file, or a content that settings.sum does not commit to, is refused, and
// then no settings.ref is made.
func commitRef(root *os.File, want fileID, sum string) error {
	if err := checkSum(root, sum); err != nil {
		return err
	}
	_, err := statRoot(root, "settings.ref")
	if errors.Is(err, os.ErrNotExist) {
		js, err := statRoot(root, "settings.json")
		if err != nil {
			return err
		}
		if js.Nlink == 2 {
			// provision crashed after its link and before it removed the
			// temporary name. Remove that name, and only if it is this file.
			if err := dropTempAlias(root, js); err != nil {
				return err
			}
			if js, err = statRoot(root, "settings.json"); err != nil {
				return err
			}
		}
		if js.Nlink != 1 {
			return unsafePath(fmt.Sprintf("settings.json has %d names, not 1, before Init gives it settings.ref", js.Nlink))
		}
		if err := linkat(root, "settings.json", "settings.ref"); err != nil {
			return &os.PathError{Op: "link", Path: "settings.ref", Err: err}
		}
		if err := root.Sync(); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	_, err = checkSettings(root, want, sum)
	return err
}

// dropTempAlias removes the temporary name that provision gave settings.json
// before it linked it, when a crash left both names. Call it under the Init
// lock, only while settings.ref is missing. It removes a name only if it has
// the form of provision's temporary names and is the file js, and only if
// exactly one such name exists; otherwise it removes nothing.
func dropTempAlias(root *os.File, js *syscall.Stat_t) error {
	d, err := syscall.Openat(fd(root), ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(d), ".")
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return err
	}
	var alias []string
	for _, name := range names {
		if !settingsTempPattern.MatchString(name) {
			continue
		}
		st, err := statRoot(root, name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if st.Ino == js.Ino && st.Dev == js.Dev {
			alias = append(alias, name)
		}
	}
	if len(alias) != 1 {
		return nil // commitRef refuses the second name
	}
	if err := syscall.Unlinkat(fd(root), alias[0]); err != nil {
		return &os.PathError{Op: "unlink", Path: alias[0], Err: err}
	}
	return root.Sync()
}

// settingsTempPattern is the form of the temporary names that writeTemp
// gives settings.json.
var settingsTempPattern = regexp.MustCompile(`^settings\.json\.[0-9a-f]{16}\.tmp$`)

// sumFile is the content of settings.sum.
type sumFile struct {
	SHA256 string `json:"sha256"`
}

var sumPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// checkSum checks that settings.sum is a plain file with one name that holds
// sum, the SHA-256 of the settings.json that the caller read.
func checkSum(root *os.File, sum string) error {
	f, err := openAt(root, "settings.sum", os.O_RDONLY, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: settings.sum is missing", ErrSettingsChanged)
		}
		return err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd(f), &st); err != nil {
		f.Close()
		return err
	}
	if st.Nlink != 1 {
		f.Close()
		return unsafePath(fmt.Sprintf("settings.sum has %d names, not 1", st.Nlink))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxJSON+1))
	f.Close()
	if err != nil {
		return err
	}
	var s sumFile
	if len(data) > maxJSON || strictDecode(data, &s) != nil || !sumPattern.MatchString(s.SHA256) {
		return fmt.Errorf("%w: settings.sum does not hold a SHA-256", ErrSettingsChanged)
	}
	if s.SHA256 != sum {
		return fmt.Errorf("%w: settings.json does not have the content that Init committed (settings.sum)", ErrSettingsChanged)
	}
	return nil
}

// checkSettings checks that settings.json and settings.ref are one plain
// file with exactly these two names, that it is want, the file that the
// caller read, that its content still has the SHA-256 sum, and that
// settings.sum holds sum. It returns the device of the file.
func checkSettings(root *os.File, want fileID, sum string) (uint64, error) {
	sf, js, err := openPlain(root, "settings.json", "settings.json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("%w: settings.json is missing", ErrSettingsChanged)
		}
		return 0, err
	}
	data, err := io.ReadAll(io.LimitReader(sf, maxJSON+1))
	sf.Close()
	if err != nil {
		return 0, err
	}
	ref, err := statRoot(root, "settings.ref")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("%w: settings.ref is missing; run Init again to complete the folder", ErrSettingsChanged)
		}
		return 0, err
	}
	if js.Ino != ref.Ino || js.Dev != ref.Dev {
		return 0, fmt.Errorf("%w: settings.json and settings.ref are not the same file", ErrSettingsChanged)
	}
	if js.Nlink != 2 {
		return 0, unsafePath(fmt.Sprintf("settings.json has %d names, not 2", js.Nlink))
	}
	if uint64(js.Dev) != want.dev || js.Ino != want.ino {
		return 0, fmt.Errorf("%w: settings.json was replaced after it was read", ErrSettingsChanged)
	}
	if digest(data) != sum {
		return 0, fmt.Errorf("%w: settings.json was written after it was read", ErrSettingsChanged)
	}
	if err := checkSum(root, sum); err != nil {
		return 0, err
	}
	return uint64(js.Dev), nil
}

// statRoot returns the fstat of the plain file name in the folder.
func statRoot(root *os.File, name string) (*syscall.Stat_t, error) {
	f, st, err := openPlain(root, name, name)
	if err != nil {
		return nil, err
	}
	f.Close()
	return st, nil
}

// Open opens a folder that Init created, with the settings it holds. It
// refuses with ErrSettingsChanged if settings.json is not the file that
// settings.ref names, if its content does not have the SHA-256 in
// settings.sum (an edit in place), or if settings.ref or settings.sum is
// missing (run Init to complete a folder without settings.ref).
func Open(dir string) (*Bounds, error) {
	root, err := openRoot(dir, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotInitialized
		}
		return nil, err
	}
	b, err := openSettings(root)
	if err != nil {
		root.Close()
		return nil, err
	}
	// Only the settings that Init committed count: settings.json must be one
	// file with settings.ref, and the file just read. A settings.json
	// replaced by another file, however valid, is refused, so no caller gets
	// a Bounds with limits the folder never committed. An Init that crashed
	// before settings.ref is completed by Init, not by Open.
	if _, err := checkSettings(root, b.settingsID, b.settingsSum); err != nil {
		root.Close()
		return nil, err
	}
	return b, nil
}

// openSettings reads settings.json. Without it, it returns
// ErrNotInitialized if settings.ref is missing too, and ErrSettingsChanged if
// settings.ref shows that an Init completed.
func openSettings(root *os.File) (*Bounds, error) {
	var f settingsFile
	sf, st, err := openPlain(root, "settings.json", "settings.json")
	if errors.Is(err, os.ErrNotExist) {
		if _, err := statRoot(root, "settings.ref"); err == nil {
			return nil, fmt.Errorf("%w: settings.json is missing, and settings.ref shows that Init completed", ErrSettingsChanged)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, ErrNotInitialized
	}
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(sf, maxJSON+1))
	sf.Close()
	if err != nil {
		return nil, err
	}
	if len(data) > maxJSON {
		return nil, fmt.Errorf("bounds: settings.json is larger than %d bytes", maxJSON)
	}
	if err := strictDecode(data, &f); err != nil {
		return nil, fmt.Errorf("bounds: settings.json: %w", err)
	}
	if err := f.check(); err != nil {
		return nil, fmt.Errorf("bounds: settings.json: %w", err)
	}
	seen := map[uint64]bool{}
	for _, ino := range f.SlotInodes {
		if ino == 0 || seen[ino] {
			return nil, fmt.Errorf("%w: settings.json: slot_inodes must be distinct and not 0", ErrCorrupt)
		}
		seen[ino] = true
	}
	if len(f.SlotInodes) != f.Slots {
		return nil, fmt.Errorf("%w: settings.json: slot_inodes must name %d slot files, not %d", ErrCorrupt, f.Slots, len(f.SlotInodes))
	}
	tokens := map[string]bool{}
	for _, tok := range f.SlotTokens {
		if !tokenPattern.MatchString(tok) || tokens[tok] {
			return nil, fmt.Errorf("%w: settings.json: slot_tokens must be distinct and match %s", ErrCorrupt, tokenPattern)
		}
		tokens[tok] = true
	}
	if len(f.SlotTokens) != f.Slots {
		return nil, fmt.Errorf("%w: settings.json: slot_tokens must name %d slot files, not %d", ErrCorrupt, f.Slots, len(f.SlotTokens))
	}
	return &Bounds{root: root, settings: f.Settings, settingsID: fileID{dev: uint64(st.Dev), ino: st.Ino}, settingsSum: digest(data), slotInodes: f.SlotInodes, slotTokens: f.SlotTokens, Now: time.Now}, nil
}

// lockDir takes an exclusive flock on dir itself, through a new open file
// description, so that two calls in one process exclude each other too. It
// returns the function that drops the lock.
func lockDir(dir *os.File) (func(), error) {
	n, err := syscall.Openat(fd(dir), ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(n, syscall.LOCK_EX); err != nil {
		syscall.Close(n)
		return nil, err
	}
	return func() { syscall.Close(n) }, nil
}

// provisionSlots creates the slot files 0 to n-1, each with a new random
// token as its content and with its second name slots/<n>.ref, and returns
// their inodes and tokens. Call it under the Init lock, before settings.json
// exists. A slot file left by an Init that did not finish is taken if it is
// a plain file with one name, or with its second name only; it keeps its
// token, or gets one if it is empty. After Init nothing writes a slot file.
func provisionSlots(root *os.File, n int) ([]uint64, []string, error) {
	slots, err := subdir(root, "slots", true)
	if err != nil {
		return nil, nil, err
	}
	defer slots.Close()
	inodes, tokens := make([]uint64, n), make([]string, n)
	for i := range n {
		if inodes[i], tokens[i], err = provisionSlot(slots, i); err != nil {
			return nil, nil, err
		}
	}
	return inodes, tokens, slots.Sync()
}

func provisionSlot(slots *os.File, i int) (uint64, string, error) {
	name, path := slotName(i), "slots/"+slotName(i)
	c, err := syscall.Openat(fd(slots), name, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if errors.Is(err, syscall.EEXIST) {
		c, err = syscall.Openat(fd(slots), name, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) || errors.Is(err, syscall.EISDIR) {
			return 0, "", unsafePath(path)
		}
		return 0, "", &os.PathError{Op: "create", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(c), name)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(c, &st); err != nil {
		return 0, "", err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return 0, "", unsafePath(path)
	}
	ref, err := statAt(slots, refName(i))
	hasRef := err == nil
	switch {
	case errors.Is(err, os.ErrNotExist):
		if st.Nlink != 1 {
			return 0, "", unsafePath(path)
		}
	case err != nil:
		return 0, "", err
	default:
		if err := checkSlot(i, &st, ref, st.Ino, uint64(st.Dev)); err != nil {
			return 0, "", err
		}
	}
	tok, err := readToken(f)
	if err != nil {
		return 0, "", unsafePath(path + " holds something other than a slot token")
	}
	if tok == "" {
		var r [tokenLen / 2]byte
		if _, err := rand.Read(r[:]); err != nil {
			return 0, "", err
		}
		tok = hex.EncodeToString(r[:])
		if _, err := f.WriteAt([]byte(tok+"\n"), 0); err != nil {
			return 0, "", err
		}
		if err := f.Sync(); err != nil {
			return 0, "", err
		}
	}
	if !hasRef {
		if err := linkat(slots, name, refName(i)); err != nil {
			return 0, "", &os.PathError{Op: "link", Path: "slots/" + refName(i), Err: err}
		}
	}
	lock, err := statAt(slots, name)
	if err != nil {
		return 0, "", err
	}
	if ref, err = statAt(slots, refName(i)); err != nil {
		return 0, "", err
	}
	if err := checkSlot(i, lock, ref, st.Ino, uint64(st.Dev)); err != nil {
		return 0, "", err
	}
	return st.Ino, tok, nil
}

// readToken reads the token of an open slot file. It returns "" for an
// empty file, and an error for any content but a token and a newline.
func readToken(f *os.File) (string, error) {
	buf := make([]byte, tokenLen+2)
	n, err := f.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if n == 0 {
		return "", nil
	}
	if n != tokenLen+1 || buf[tokenLen] != '\n' || !tokenPattern.Match(buf[:tokenLen]) {
		return "", errors.New("not a slot token")
	}
	return string(buf[:tokenLen]), nil
}

func slotName(n int) string { return strconv.Itoa(n) + ".lock" }
func refName(n int) string  { return strconv.Itoa(n) + ".ref" }

// openPlain opens name in dir read only, close-on-exec, without blocking,
// never through a symbolic link and never creating it, and returns it with
// its fstat. It refuses anything but a plain file. It checks no link count.
func openPlain(dir *os.File, name, path string) (*os.File, *syscall.Stat_t, error) {
	c, err := syscall.Openat(fd(dir), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, unsafePath(path)
		}
		return nil, nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(c, &st); err != nil {
		syscall.Close(c)
		return nil, nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		syscall.Close(c)
		return nil, nil, unsafePath(path)
	}
	return os.NewFile(uintptr(c), name), &st, nil
}

// statAt returns the fstat of the plain file name in slots.
func statAt(slots *os.File, name string) (*syscall.Stat_t, error) {
	f, st, err := openPlain(slots, name, "slots/"+name)
	if err != nil {
		return nil, err
	}
	f.Close()
	return st, nil
}

// checkSlot checks the names of slot n: slots/<n>.lock and slots/<n>.ref
// are the same file, it has exactly these two names, its inode is the one
// that Init recorded, and it is on dev, the file system of settings.json.
// Admit then checks the token in the file.
//
// The second name keeps the inode in use as long as it exists, with or
// without a holder, so no other file can get its number. A file with the
// recorded number at slots/<n>.lock that is not also at slots/<n>.ref, or
// that has another name besides, is refused. A replacement that got a freed
// number and both names still lacks the token.
func checkSlot(n int, lock, ref *syscall.Stat_t, wantIno, dev uint64) error {
	if lock.Ino != ref.Ino || lock.Dev != ref.Dev {
		return fmt.Errorf("%w: slots/%s and slots/%s are not the same file", ErrSlotChanged, slotName(n), refName(n))
	}
	if lock.Nlink != 2 {
		return unsafePath(fmt.Sprintf("slots/%s has %d names, not 2", slotName(n), lock.Nlink))
	}
	if lock.Ino != wantIno || uint64(lock.Dev) != dev {
		return fmt.Errorf("%w: slots/%s is not the file Init created", ErrSlotChanged, slotName(n))
	}
	return nil
}

// Close closes the folder. Slots that were admitted stay held until released.
func (b *Bounds) Close() error { return b.root.Close() }

// Settings returns the settings of the folder.
func (b *Bounds) Settings() Settings { return b.settings }

// Slot is one admitted run. The slot stays held as long as its file is open:
// until Release, or until the process ends in any way. The descriptor is
// read only: neither Admit nor Release writes the slot file.
//
// A caller may drop its *Slot without Release and rely on its exit: the
// package keeps the open file in held, so garbage collection never closes
// it (an unreachable *os.File is closed by its finalizer, which would drop
// the flock while the process still works).
type Slot struct {
	f *os.File
	n int
}

// held keeps every admitted slot file reachable until Release or the end of
// the process.
var held = struct {
	sync.Mutex
	files map[*os.File]struct{}
}{files: map[*os.File]struct{}{}}

func hold(f *os.File) {
	held.Lock()
	held.files[f] = struct{}{}
	held.Unlock()
}

func unhold(f *os.File) {
	held.Lock()
	delete(held.files, f)
	held.Unlock()
}

// Number is the slot's number, from 0.
func (s *Slot) Number() int { return s.n }

// Release frees the slot by closing its descriptor, which drops the flock.
// It writes nothing, so a name the file got after Admit, inside the folder
// or outside it, keeps its content. It is safe to call twice.
func (s *Slot) Release() error {
	if s.f == nil {
		return nil
	}
	err := s.f.Close() // closing the only descriptor drops the flock
	unhold(s.f)
	s.f = nil
	return err
}

// Admit takes a free slot for holder, a name for people (for example "cli" or
// "service"), or returns ErrBusy. It never waits. A slot is free only when no
// live process holds the flock of the file that Init created for it; what a
// file says is never consulted, so a holder that died frees its slot and a
// live holder keeps it.
//
// Admit first checks every slot file: slots/<n>.lock and slots/<n>.ref must
// be one plain file with exactly these two names, with the inode that Init
// recorded, on the file system of settings.json, and it must hold the token
// that Init wrote into it and recorded. Otherwise it admits nobody
// and returns ErrSlotChanged (or ErrUnsafePath for a symbolic link, a third
// name or a special file): a file renamed away, moved or replaced may still
// be locked by a live holder that Admit cannot see. The second name keeps
// the original inode in use, so no replacement can get its number, with or
// without a holder, and a replacement that got the number of a freed
// original does not hold its token.
func (b *Bounds) Admit(holder string) (*Slot, error) {
	// settings.json and settings.ref must still be the file this Bounds read:
	// Init has completed, and nobody took the settings away.
	dev, err := checkSettings(b.root, b.settingsID, b.settingsSum)
	if err != nil {
		return nil, err
	}
	slots, err := subdir(b.root, "slots", false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: slots/ is missing", ErrSlotChanged)
		}
		return nil, err
	}
	defer slots.Close()
	// Opened close-on-exec, so a child process never inherits a slot.
	files := make([]*os.File, 0, b.settings.Slots)
	defer func() {
		for _, f := range files {
			if f != nil {
				f.Close()
			}
		}
	}()
	for n := range b.settings.Slots {
		f, lock, err := openPlain(slots, slotName(n), "slots/"+slotName(n))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("%w: slots/%s is missing", ErrSlotChanged, slotName(n))
			}
			return nil, err
		}
		files = append(files, f)
		ref, err := statAt(slots, refName(n))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("%w: slots/%s is missing", ErrSlotChanged, refName(n))
			}
			return nil, err
		}
		if err := checkSlot(n, lock, ref, b.slotInodes[n], dev); err != nil {
			return nil, err
		}
		if tok, err := readToken(f); err != nil || tok != b.slotTokens[n] {
			return nil, fmt.Errorf("%w: slots/%s does not hold the token Init gave it", ErrSlotChanged, slotName(n))
		}
	}
	for n, f := range files {
		if err := syscall.Flock(fd(f), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			if errors.Is(err, syscall.EWOULDBLOCK) {
				continue
			}
			return nil, err
		}
		// History for people only: the last process admitted to the slot.
		// It is replaced by a rename, never written through, and nobody
		// reads it to decide anything. It is best effort: a failed write
		// does not fail the admission, which the flock alone makes. Now may take time, so the folder is
		// found again from the root after it: the history goes only into
		// the slots/ that Admit checked, holding the slot file it locked.
		since := b.Now().UTC().Format(time.RFC3339)
		dest, err := sameSlotsDir(b.root, slots, n, f)
		if err != nil {
			return nil, err // the deferred close drops the flock
		}
		files[n] = nil // kept open: the slot
		hold(f)        // and reachable until Release, whatever the caller keeps
		_ = writeJSON(dest, strconv.Itoa(n)+".json", map[string]any{"holder": holder, "pid": os.Getpid(), "since": since})
		dest.Close()
		return &Slot{f: f, n: n}, nil
	}
	return nil, ErrBusy
}

// sameSlotsDir opens slots/ from root again and returns it if it is still
// checked, the folder Admit checked, and its slot file n is still lock, the
// file Admit locked. Otherwise it returns ErrSlotChanged.
func sameSlotsDir(root, checked *os.File, n int, lock *os.File) (*os.File, error) {
	dest, err := subdir(root, "slots", false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: slots/ moved during Admit", ErrSlotChanged)
		}
		return nil, err
	}
	var want, got, held syscall.Stat_t
	if err := syscall.Fstat(fd(checked), &want); err != nil {
		dest.Close()
		return nil, err
	}
	if err := syscall.Fstat(fd(dest), &got); err != nil {
		dest.Close()
		return nil, err
	}
	if got.Ino != want.Ino || got.Dev != want.Dev {
		dest.Close()
		return nil, fmt.Errorf("%w: slots/ moved during Admit", ErrSlotChanged)
	}
	if err := syscall.Fstat(fd(lock), &held); err != nil {
		dest.Close()
		return nil, err
	}
	st, err := statAt(dest, slotName(n))
	if err != nil || st.Ino != held.Ino || st.Dev != held.Dev {
		dest.Close()
		return nil, fmt.Errorf("%w: slots/%s moved during Admit", ErrSlotChanged, slotName(n))
	}
	return dest, nil
}

// Kind is what a task spends.
type Kind string

const (
	Turn     Kind = "turn"
	Revision Kind = "revision"
)

// Limits are what one authorization grants.
type Limits struct {
	Turns     int `json:"turns"`
	Revisions int `json:"revisions"`
}

func (l *Limits) of(k Kind) *int {
	if k == Revision {
		return &l.Revisions
	}
	return &l.Turns
}

// Authorization is one decision of a person to let a task work unattended.
type Authorization struct {
	ID     string `json:"id"`   // new for each decision; never reused, not even for another task
	Task   string `json:"task"` // the task, for example a run ID
	By     string `json:"by"`   // who decided, for the evidence
	Limits Limits `json:"limits"`
}

// Budget is the state of one task.
type Budget struct {
	Task          string `json:"task"`
	Authorization string `json:"authorization"`
	By            string `json:"by"`
	Limits        Limits `json:"limits"`
	Used          Limits `json:"used"`
}

// Event is one line of a task's ledger.
type Event struct {
	At            string  `json:"at"`
	Event         string  `json:"event"` // authorized, spent or rejected
	Task          string  `json:"task"`
	Authorization string  `json:"authorization"`
	By            string  `json:"by,omitempty"`
	Limits        *Limits `json:"limits,omitempty"` // what an authorized event grants
	Kind          Kind    `json:"kind,omitempty"`
	Used          int     `json:"used,omitempty"`
	Limit         int     `json:"limit,omitempty"`
	PID           int     `json:"pid"`
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func checkID(what, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("bounds: %s %q must match %s", what, id, idPattern)
	}
	return nil
}

// checkBy checks who decided an authorization: from 1 to MaxBy bytes of
// valid UTF-8 without control characters.
func checkBy(by string) error {
	if by == "" {
		return errors.New("bounds: an authorization names who decided it")
	}
	if len(by) > MaxBy {
		return fmt.Errorf("bounds: who decided an authorization must be at most %d bytes, not %d", MaxBy, len(by))
	}
	if !utf8.ValidString(by) || strings.IndexFunc(by, unicode.IsControl) >= 0 {
		return errors.New("bounds: who decided an authorization must be valid UTF-8 without control characters")
	}
	return nil
}

// Authorize gives a task a new budget, and replaces what was left of the old
// one. The authorization ID must be new in the whole folder, so the same
// decision cannot renew a task twice nor cover a second task.
//
// The grant counts once its authorized event is in the ledger. Until then the
// old budget stays in force. The ID is reserved by creating
// authorizations/<id>, after the checks of the input, the task's state and
// the grant history. A failure before the reservation leaves the ID free. A
// failure after it, while writing the task into the file or before the
// ledger event, leaves the ID used up and grants nothing. A failure after the ledger event is completed by the next call on
// the task, which writes budget.json.
//
// Authorize calls, in every process, run one after the other from the scan
// of the ledgers to the grant in the ledger: each holds an exclusive flock on
// the folder itself (the lock that Init takes too), after the lock of its
// task. Right before it appends, and again after, Authorize checks that
// authorizations/<id> still names the task; if the reservation was lost, it
// fails with ErrCorrupt and reports no grant.
func (b *Bounds) Authorize(a Authorization) (Budget, error) {
	if err := checkID("task", a.Task); err != nil {
		return Budget{}, err
	}
	if err := checkID("authorization", a.ID); err != nil {
		return Budget{}, err
	}
	if err := checkBy(a.By); err != nil {
		return Budget{}, err
	}
	if err := b.settings.checkLimits(a.Limits); err != nil {
		return Budget{}, err
	}
	var budget Budget
	err := b.withTask(a.Task, true, func(t *taskCall) error {
		// The state must hold together before a person's grant replaces it.
		if _, err := b.load(t); err != nil {
			return err
		}
		// One grant at a time in the whole folder, across processes. Only
		// Authorize and Init take this lock, and Init takes no task lock, so
		// waiting for it under the task's lock cannot deadlock.
		unlock, err := lockDir(b.root)
		if err != nil {
			return err
		}
		defer unlock()
		auths, err := subdir(b.root, "authorizations", true)
		if err != nil {
			return err
		}
		defer auths.Close()
		// The ledgers are the durable history of every grant. An ID that
		// any task's ledger names stays used, even if its file is gone.
		if used, err := b.grantedBefore(a.ID); err != nil {
			return err
		} else if used {
			return fmt.Errorf("%w: %s", ErrAuthorizationUsed, a.ID)
		}
		// The reservation. Once the file exists the ID stays used, even if
		// writing it or the ledger event fails: that fails closed.
		if _, err := createOnce(auths, a.ID, []byte(a.Task+"\n")); err != nil {
			if errors.Is(err, syscall.EEXIST) {
				return fmt.Errorf("%w: %s", ErrAuthorizationUsed, a.ID)
			}
			return err
		}
		// The reservation must still be there, naming this task, right
		// before the grant is appended and once it is in the ledger.
		owner := func() error {
			if err := b.checkOwner(a.ID, a.Task); err != nil {
				return fmt.Errorf("%w: the reservation of %s was lost during the call", ErrCorrupt, a.ID)
			}
			return nil
		}
		t.beforeAppend = owner
		limits := a.Limits
		if err := b.record(t, Event{Event: "authorized", Task: a.Task, Authorization: a.ID, By: a.By, Limits: &limits}); err != nil {
			return err
		}
		if err := owner(); err != nil {
			return err
		}
		budget = Budget{Task: a.Task, Authorization: a.ID, By: a.By, Limits: a.Limits}
		return writeJSON(t.dir, "budget.json", budget)
	})
	return budget, err
}

// Spend takes one unit of kind from the task's budget before the work starts.
// When the budget of that kind is spent, it records the rejection and returns
// ErrExhausted. The spend is in the ledger before Spend returns, so a restart
// neither forgets it nor gives it back. An error other than nil means: do not
// do the work.
func (b *Bounds) Spend(task string, kind Kind) (Budget, error) {
	if err := checkID("task", task); err != nil {
		return Budget{}, err
	}
	if kind != Turn && kind != Revision {
		return Budget{}, fmt.Errorf("bounds: unknown kind %q", kind)
	}
	var budget Budget
	err := b.withTask(task, true, func(t *taskCall) error {
		cur, err := b.load(t)
		if err != nil {
			return err
		}
		if cur == nil {
			return ErrNotAuthorized
		}
		budget = *cur
		used, limit := budget.Used.of(kind), *budget.Limits.of(kind)
		e := Event{Task: task, Authorization: budget.Authorization, Kind: kind, Used: *used, Limit: limit}
		if *used >= limit {
			e.Event = "rejected"
			if err := b.record(t, e); err != nil {
				return err
			}
			return ErrExhausted
		}
		*used++
		e.Event, e.Used = "spent", *used
		if err := b.record(t, e); err != nil {
			return err
		}
		return writeJSON(t.dir, "budget.json", budget)
	})
	return budget, err
}

// Budget returns the state of a task, or ErrNotAuthorized.
func (b *Bounds) Budget(task string) (Budget, error) {
	if err := checkID("task", task); err != nil {
		return Budget{}, err
	}
	var budget Budget
	err := b.withTask(task, false, func(t *taskCall) error {
		cur, err := b.load(t)
		if err != nil {
			return err
		}
		if cur == nil {
			return ErrNotAuthorized
		}
		budget = *cur
		return nil
	})
	return budget, err
}

// Evidence returns the ledger of a task, oldest first, after checking that it
// holds together with budget.json and the authorization files.
func (b *Bounds) Evidence(task string) ([]Event, error) {
	if err := checkID("task", task); err != nil {
		return nil, err
	}
	var events []Event
	err := b.withTask(task, false, func(t *taskCall) error {
		cur, err := b.load(t)
		if err != nil {
			return err
		}
		if cur == nil {
			return ErrNotAuthorized
		}
		events, _, err = readLedger(t.dir)
		return err
	})
	return events, err
}

// taskCall is one call on a task, under the lock of the task's folder.
type taskCall struct {
	name string
	dir  *os.File
	// ledger is the ledger that the call read and wrote: the file and its
	// size. It is the zero value while the task has no ledger.
	ledger fileID
	// beforeAppend, if set, runs in record after the time is taken and
	// before the ledger is written. An error stops the append.
	beforeAppend func() error
}

// fileID is a file and its size: the device and inode, and the bytes.
type fileID struct {
	dev, ino uint64
	size     int64
}

func idOf(st *syscall.Stat_t) fileID {
	return fileID{dev: uint64(st.Dev), ino: st.Ino, size: st.Size}
}

// withTask runs fn with the task's folder, under an exclusive flock on that
// folder itself, so that processes change one budget one after the other.
// The lock is on the open folder that holds the ledger, not on a file in it
// that a name could replace. After it gets the lock, withTask checks that
// tasks/<task> still is that folder, and refuses with ErrCorrupt if it was
// renamed or replaced while it waited. record checks it again, with the
// ledger, before and after it appends; and withTask checks both once more
// before it reports success, so a call whose folder or ledger moved during
// the call fails. Without create, a task that has no folder is
// ErrNotAuthorized.
func (b *Bounds) withTask(task string, create bool, fn func(t *taskCall) error) error {
	tasks, err := subdir(b.root, "tasks", create)
	if err != nil {
		return notAuthorizedIfMissing(err)
	}
	defer tasks.Close()
	dir, err := subdir(tasks, task, create)
	if err != nil {
		return notAuthorizedIfMissing(err)
	}
	defer dir.Close()
	// dir is a new open file description, so the lock excludes other calls
	// of this process too.
	if err := syscall.Flock(fd(dir), syscall.LOCK_EX); err != nil {
		return err
	}
	if err := b.sameTaskDir(task, dir); err != nil {
		return err
	}
	t := &taskCall{name: task, dir: dir}
	if err := fn(t); err != nil {
		return err
	}
	return b.checkTask(t)
}

// checkTask checks that tasks/<task> still is the locked folder, and that
// its ledger.jsonl still is the ledger the call read and wrote, with the
// same size, or still is missing if the call found none.
func (b *Bounds) checkTask(t *taskCall) error {
	if err := b.sameTaskDir(t.name, t.dir); err != nil {
		return err
	}
	f, err := openAt(t.dir, "ledger.jsonl", os.O_RDONLY, false)
	if errors.Is(err, os.ErrNotExist) && t.ledger == (fileID{}) {
		return nil
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: the ledger of %s was moved or removed during the call", ErrCorrupt, t.name)
		}
		return err
	}
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd(f), &st); err != nil {
		return err
	}
	if idOf(&st) != t.ledger {
		return fmt.Errorf("%w: the ledger of %s was replaced or changed during the call", ErrCorrupt, t.name)
	}
	return nil
}

// sameTaskDir checks that tasks/<task>, reached again from the folder, is
// the open folder dir.
func (b *Bounds) sameTaskDir(task string, dir *os.File) error {
	changed := fmt.Errorf("%w: tasks/%s was renamed or replaced during the call", ErrCorrupt, task)
	tasks, err := subdir(b.root, "tasks", false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return changed
		}
		return err
	}
	defer tasks.Close()
	now, err := subdir(tasks, task, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return changed
		}
		return err
	}
	defer now.Close()
	var a, c syscall.Stat_t
	if err := syscall.Fstat(fd(dir), &a); err != nil {
		return err
	}
	if err := syscall.Fstat(fd(now), &c); err != nil {
		return err
	}
	if a.Ino != c.Ino || a.Dev != c.Dev {
		return changed
	}
	return nil
}

func notAuthorizedIfMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotAuthorized
	}
	return err
}

// load returns the budget in force, or nil if the task has none, after it
// checks the ledger, budget.json and the authorization files of every grant
// in the ledger against each other and against the settings. Call it under
// the task's lock. It notes in t which ledger it read.
//
// budget.json must equal the state after the whole ledger. The one exception
// is a crash between the ledger and budget.json: then budget.json equals the
// state before the last event, and load completes it. Anything else is
// ErrCorrupt, and load changes nothing.
func (b *Bounds) load(t *taskCall) (*Budget, error) {
	dir, task := t.dir, t.name
	events, ledger, err := readLedger(dir)
	if err != nil {
		return nil, err
	}
	t.ledger = ledger
	prev, cur, grants, err := b.replay(task, events)
	if err != nil {
		return nil, err
	}
	// Every grant the ledger holds, not only the one in force, keeps its file
	// naming this task. Checked before any write.
	for _, id := range grants {
		if err := b.checkOwner(id, task); err != nil {
			return nil, err
		}
	}
	var file Budget
	found, err := readJSON(dir, "budget.json", &file)
	if err != nil {
		if errors.Is(err, ErrUnsafePath) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	var snap *Budget
	if found {
		snap = &file
	}
	switch {
	case same(snap, cur):
	case same(snap, prev):
		if err := writeJSON(dir, "budget.json", *cur); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: budget.json of %s does not match its ledger", ErrCorrupt, task)
	}
	return cur, nil
}

func same(a, b *Budget) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// replay checks every event of a task's ledger and returns the state before
// and after the last event, and the ID of every grant, oldest first. A state
// is nil while the task has no grant.
func (b *Bounds) replay(task string, events []Event) (prev, cur *Budget, grants []string, err error) {
	bad := func(i int, why string) error {
		return fmt.Errorf("%w: ledger of %s, line %d: %s", ErrCorrupt, task, i+1, why)
	}
	ids := map[string]bool{}
	for i, e := range events {
		if e.Task != task || !validTime(e.At) || e.PID <= 0 {
			return nil, nil, nil, bad(i, "wrong task, time or process")
		}
		prev = cur
		switch e.Event {
		case "authorized":
			if checkID("authorization", e.Authorization) != nil || ids[e.Authorization] || checkBy(e.By) != nil ||
				e.Limits == nil || b.settings.checkLimits(*e.Limits) != nil || e.Kind != "" || e.Used != 0 || e.Limit != 0 {
				return nil, nil, nil, bad(i, "not a valid authorization")
			}
			ids[e.Authorization] = true
			grants = append(grants, e.Authorization)
			cur = &Budget{Task: task, Authorization: e.Authorization, By: e.By, Limits: *e.Limits}
		case "spent", "rejected":
			if cur == nil || e.Authorization != cur.Authorization || (e.Kind != Turn && e.Kind != Revision) ||
				e.By != "" || e.Limits != nil {
				return nil, nil, nil, bad(i, "not a spend of the authorization in force")
			}
			next := *cur
			used, limit := next.Used.of(e.Kind), *next.Limits.of(e.Kind)
			if e.Limit != limit {
				return nil, nil, nil, bad(i, "wrong limit")
			}
			if e.Event == "spent" {
				if e.Used != *used+1 || e.Used > limit {
					return nil, nil, nil, bad(i, "wrong count")
				}
				*used++
			} else if e.Used != *used || e.Used != limit {
				return nil, nil, nil, bad(i, "a rejection below the limit")
			}
			cur = &next
		default:
			return nil, nil, nil, bad(i, "unknown event")
		}
	}
	return prev, cur, grants, nil
}

// timePattern is the grammar of RFC 3339 for a time in UTC, with "Z": two
// digits for each field, and a point before any fraction. time.Parse alone
// accepts a one-digit hour and a comma.
var timePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?Z$`)

// validTime reports whether at is an RFC 3339 time in UTC, with "Z".
func validTime(at string) bool {
	if !timePattern.MatchString(at) {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return false
	}
	_, offset := t.Zone()
	return offset == 0
}

// grantedBefore reports whether the ledger of any task holds an authorized
// event with id. It reads the other tasks' ledgers without waiting for their
// locks, and fails closed on a ledger that does not end in a newline: see
// ledgerGrants. A line that does not decode is ErrCorrupt.
func (b *Bounds) grantedBefore(id string) (bool, error) {
	tasks, err := subdir(b.root, "tasks", false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer tasks.Close()
	names, err := tasks.Readdirnames(-1)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		if checkID("task", name) != nil {
			return false, fmt.Errorf("%w: tasks/%s is not a task", ErrCorrupt, name)
		}
		found, err := ledgerGrants(tasks, name, id)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// ledgerGrants reports whether the ledger of task holds a grant of id.
//
// A ledger that does not end in a newline is never read as if its last line
// were absent, since that line may be a complete grant whose authorization
// file is gone. If another call holds the task's lock, it may be appending
// that line right now: ledgerGrants returns ErrLedgerBusy, and Authorize
// writes nothing. It never waits for the lock, so two Authorize calls that
// scan each other's task cannot deadlock. If nobody holds the lock, it reads
// the ledger again under a shared lock, and a ledger that still ends in a
// partial line is ErrCorrupt.
func ledgerGrants(tasks *os.File, task, id string) (bool, error) {
	dir, err := subdir(tasks, task, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer dir.Close()
	f, err := openAt(dir, "ledger.jsonl", os.O_RDONLY, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		return false, err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		// dir is a new open file description: the shared lock conflicts
		// with the exclusive lock of any call on the task, in this process too.
		if err := syscall.Flock(fd(dir), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return false, fmt.Errorf("%w: the ledger of %s", ErrLedgerBusy, task)
			}
			return false, err
		}
		if f, err = openAt(dir, "ledger.jsonl", os.O_RDONLY, false); err != nil {
			return false, err
		}
		data, err = io.ReadAll(f)
		f.Close()
		if err != nil {
			return false, err
		}
		if len(data) > 0 && data[len(data)-1] != '\n' {
			return false, fmt.Errorf("%w: the ledger of %s ends in a partial line", ErrCorrupt, task)
		}
	}
	if len(data) == 0 {
		return false, nil
	}
	for n, line := range bytes.Split(data[:len(data)-1], []byte("\n")) {
		var e Event
		if err := strictDecode(line, &e); err != nil {
			return false, fmt.Errorf("%w: ledger of %s, line %d: %v", ErrCorrupt, task, n+1, err)
		}
		if e.Event == "authorized" && e.Authorization == id {
			return true, nil
		}
	}
	return false, nil
}

// checkOwner checks that authorizations/<id> exists and names task.
func (b *Bounds) checkOwner(id, task string) error {
	auths, err := subdir(b.root, "authorizations", false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: authorization %s has no file", ErrCorrupt, id)
		}
		return err
	}
	defer auths.Close()
	f, err := openAt(auths, id, os.O_RDONLY, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: authorization %s has no file", ErrCorrupt, id)
		}
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return err
	}
	if string(data) != task+"\n" {
		return fmt.Errorf("%w: authorization %s is not for %s", ErrCorrupt, id, task)
	}
	return nil
}

// readLedger reads the ledger of a task folder, and returns its events and
// which file it read: the zero fileID if there is no ledger.
func readLedger(dir *os.File) ([]Event, fileID, error) {
	f, err := openAt(dir, "ledger.jsonl", os.O_RDONLY, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fileID{}, nil
		}
		return nil, fileID{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fileID{}, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd(f), &st); err != nil {
		return nil, fileID{}, err
	}
	id := idOf(&st)
	if id.size != int64(len(data)) {
		return nil, fileID{}, fmt.Errorf("%w: the ledger changed while it was read", ErrCorrupt)
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return nil, fileID{}, fmt.Errorf("%w: the ledger ends in a partial line", ErrCorrupt)
	}
	var events []Event
	for i, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if len(data) == 0 {
			break
		}
		var e Event
		if err := strictDecode(line, &e); err != nil {
			return nil, fileID{}, fmt.Errorf("%w: ledger line %d: %v", ErrCorrupt, i+1, err)
		}
		events = append(events, e)
	}
	return events, id, nil
}

// record appends e to the ledger that load read. Before it appends, it
// checks that the task's folder and the ledger are those the call loaded,
// unchanged; it creates a ledger only for the first grant of a task that had
// none, and only if no ledger appeared since. After it appends, it checks the
// folder and the ledger again: if they moved, the event is in the moved
// ledger, which still counts it, and the call fails, so its work is not done.
func (b *Bounds) record(t *taskCall, e Event) error {
	e.At, e.PID = b.Now().UTC().Format(time.RFC3339Nano), os.Getpid()
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if t.beforeAppend != nil {
		if err := t.beforeAppend(); err != nil {
			return err
		}
	}
	if err := b.checkTask(t); err != nil {
		return err
	}
	var f *os.File
	if t.ledger == (fileID{}) {
		if e.Event != "authorized" {
			return fmt.Errorf("%w: the task %s has no ledger", ErrCorrupt, t.name)
		}
		n, err := syscall.Openat(fd(t.dir), "ledger.jsonl", syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
		if err != nil {
			if errors.Is(err, syscall.EEXIST) {
				return fmt.Errorf("%w: a ledger of %s appeared during the call", ErrCorrupt, t.name)
			}
			return &os.PathError{Op: "create", Path: "ledger.jsonl", Err: err}
		}
		f = os.NewFile(uintptr(n), "ledger.jsonl")
	} else {
		f, err = openAt(t.dir, "ledger.jsonl", os.O_WRONLY|os.O_APPEND, true)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: the ledger of %s was moved or removed during the call", ErrCorrupt, t.name)
			}
			return err
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(fd(f), &st); err != nil {
			f.Close()
			return err
		}
		if idOf(&st) != t.ledger {
			f.Close()
			return fmt.Errorf("%w: the ledger of %s was replaced or changed during the call", ErrCorrupt, t.name)
		}
	}
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	var st syscall.Stat_t
	if err == nil {
		err = syscall.Fstat(fd(f), &st)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = t.dir.Sync()
	}
	if err != nil {
		return err
	}
	if b.afterAppend != nil {
		b.afterAppend()
	}
	want := t.ledger
	want.dev, want.ino = uint64(st.Dev), st.Ino
	want.size += int64(len(line) + 1)
	if idOf(&st) != want {
		return fmt.Errorf("%w: the ledger of %s changed during the call", ErrCorrupt, t.name)
	}
	t.ledger = want
	return b.checkTask(t)
}

// The file system, reached only from an open folder.

func fd(f *os.File) int { return int(f.Fd()) }

func unsafePath(name string) error { return fmt.Errorf("%w: %s", ErrUnsafePath, name) }

// openRoot opens the folder itself, and creates missing folders on the way
// if create is set. It walks the path one name at a time from "/" or the
// working folder, each name relative to the folder before it, so no name of
// the path, not the last one nor one before it, may be a symbolic link. A
// trailing slash changes nothing.
func openRoot(path string, create bool) (*os.File, error) {
	if path == "" {
		return nil, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
	}
	start := "."
	if strings.HasPrefix(path, "/") {
		start = "/"
	}
	cur, err := syscall.Open(start, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: start, Err: err}
	}
	for _, name := range strings.Split(path, "/") {
		if name == "" || name == "." {
			continue
		}
		next, err := dirAt(cur, name, create)
		syscall.Close(cur)
		if err != nil {
			if errors.Is(err, ErrUnsafePath) {
				return nil, unsafePath(path)
			}
			return nil, err
		}
		cur = next
	}
	return os.NewFile(uintptr(cur), path), nil
}

// subdir opens the folder name in parent, and creates it first if create is
// set. It refuses a symbolic link or anything that is not a folder.
func subdir(parent *os.File, name string, create bool) (*os.File, error) {
	n, err := dirAt(fd(parent), name, create)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(n), name), nil
}

func dirAt(parent int, name string, create bool) (int, error) {
	if create {
		if err := syscall.Mkdirat(parent, name, 0o700); err != nil && !errors.Is(err, syscall.EEXIST) {
			return -1, &os.PathError{Op: "mkdir", Path: name, Err: err}
		}
	}
	n, err := syscall.Openat(parent, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return -1, unsafePath(name)
		}
		return -1, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return n, nil
}

// openAt opens the plain file name in dir, never through a symbolic link. It
// opens without blocking, so a FIFO cannot hang it, and never truncates. It
// refuses anything but a regular file, and, to write, a file with a second
// name (a hard link), whose other name may be outside the folder.
func openAt(dir *os.File, name string, flag int, write bool) (*os.File, error) {
	n, err := syscall.Openat(fd(dir), name, flag|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		// ENXIO: a FIFO without a reader, opened to write.
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) || errors.Is(err, syscall.EISDIR) {
			return nil, unsafePath(name)
		}
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(n, &st); err != nil {
		syscall.Close(n)
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || (write && st.Nlink != 1) {
		syscall.Close(n)
		return nil, unsafePath(name)
	}
	if err := syscall.SetNonblock(n, false); err != nil {
		syscall.Close(n)
		return nil, err
	}
	return os.NewFile(uintptr(n), name), nil
}

// createOnce creates name in dir exclusively and writes data into it. It
// fails with EEXIST if the name exists. created reports whether the file was
// created. A failure after the creation leaves the file in place: for an
// authorization the name is the reservation and stays taken, and writeTemp
// removes its own temporary file.
func createOnce(dir *os.File, name string, data []byte) (created bool, err error) {
	n, err := syscall.Openat(fd(dir), name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(n), name)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	// The new name is made durable even when its content failed.
	if serr := dir.Sync(); err == nil {
		err = serr
	}
	return true, err
}

// writeTemp writes data to a new file with a random name next to name, and
// returns that name. The file is created exclusively, so no existing file,
// link or other writer's file is ever opened.
func writeTemp(dir *os.File, name string, data []byte) (string, error) {
	for range 3 {
		var r [8]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		tmp := name + "." + hex.EncodeToString(r[:]) + ".tmp"
		created, err := createOnce(dir, tmp, data)
		if errors.Is(err, syscall.EEXIST) {
			continue
		}
		if err != nil && created {
			_ = syscall.Unlinkat(fd(dir), tmp)
		}
		return tmp, err
	}
	return "", fmt.Errorf("bounds: no free temporary name next to %s", name)
}

// writeJSON replaces name in dir in one step: a crash leaves the old or the
// new content, never a mix. The rename replaces a link at name, and never
// writes through it.
func writeJSON(dir *os.File, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := writeTemp(dir, name, append(data, '\n'))
	if err != nil {
		return err
	}
	if err := syscall.Renameat(fd(dir), tmp, fd(dir), name); err != nil {
		_ = syscall.Unlinkat(fd(dir), tmp)
		if errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
			return unsafePath(name)
		}
		return err
	}
	return dir.Sync()
}

// readJSON reads name in dir strictly. found is false if it does not exist.
func readJSON(dir *os.File, name string, v any) (found bool, err error) {
	f, err := openAt(dir, name, os.O_RDONLY, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxJSON+1))
	if err != nil {
		return true, err
	}
	if len(data) > maxJSON {
		return true, fmt.Errorf("bounds: %s is larger than %d bytes", name, maxJSON)
	}
	if err := strictDecode(data, v); err != nil {
		return true, fmt.Errorf("bounds: %s: %w", name, err)
	}
	return true, nil
}

// strictDecode decodes exactly one JSON value with only known fields.
func strictDecode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("data after the value")
	}
	return nil
}

// linkat gives the file oldname in dir the second name newname, or fails
// with EEXIST. The syscall package has no wrapper for it.
func linkat(dir *os.File, oldname, newname string) error {
	o, err := syscall.BytePtrFromString(oldname)
	if err != nil {
		return err
	}
	n, err := syscall.BytePtrFromString(newname)
	if err != nil {
		return err
	}
	_, _, e := syscall.Syscall6(syscall.SYS_LINKAT, uintptr(fd(dir)), uintptr(unsafe.Pointer(o)), uintptr(fd(dir)), uintptr(unsafe.Pointer(n)), 0, 0)
	if e != 0 {
		return e
	}
	return nil
}
