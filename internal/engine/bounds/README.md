# bounds (pilot)

This package limits unattended work: how many runs may work at the same time
(slots), and how many agent turns and revisions one task may spend before a
person authorizes more (budgets). It is a pilot of roadmap phase 3. Nothing
in the engine, the command line or the pipeline calls it, and no document
outside this folder describes it yet. When it is wired in, a separate change
records the decision in an ADR and moves this contract to `docs/specs/`.

## The folder

Every process that uses the package shares one folder. `Init` or `Open`
opens the folder once. It walks the folder's path one name at a time from
`/` (or from the working folder for a relative path), and no name of the
path may be a symbolic link: not the last one, with or without a trailing
slash, and not one before it (`ErrUnsafePath`). `Init` creates missing
folders on the way the same way. The package then reaches every file from
that open folder, one name at a time, without following a symbolic link.
Renaming the folder's path later, or putting a link at it, does not move the
writes.

Locks are `flock`s on folders, not on files that a name could replace:
`Init` holds one on the folder itself while it checks for, and creates, the
slot files, `settings.sum`, `settings.json` and `settings.ref`, and
`Authorize` holds the same one, after its task's lock, from its scan of the
ledgers to its grant. Every call on a task holds one on
`tasks/<task>/` itself, the open folder that holds the ledger, and then
checks that `tasks/<task>` is still that folder (`ErrCorrupt` if it was
renamed or replaced while the call waited). It checks again, with the
ledger, right before and right after it appends an event, and once more
before it reports success: `tasks/<task>` must still be the locked folder,
and `ledger.jsonl` in it must still be the file the call read, with the size
it read plus what the call appended. Otherwise the call fails with
`ErrCorrupt`. A call creates `ledger.jsonl` only for the first grant of a
task whose folder had no ledger when it was loaded, and only if none
appeared since; it never creates a ledger to append a spend or a
rejection. An event appended before a move is in the moved ledger, which
counts it; the call that appended it still fails, so its work is not done.

| Path | Written by | Content |
| --- | --- | --- |
| `settings.json` | `Init`, once | The settings and the slot files' inodes and tokens, below |
| `settings.sum` | `Init`, once | `{"sha256": "<64 hex>"}`: the SHA-256 of the content of `settings.json`, in a file of its own with one name. Written before `settings.json` is committed |
| `settings.ref` | `Init`, once | A second name (hard link) of `settings.json`, made right after `Init` commits it. Its existence proves that an `Init` completed |
| `slots/<n>.lock` | `Init`, once | The slot's token (32 lowercase hex digits from 16 random bytes) and a newline. Created and written by the `Init` that writes `settings.json`; never written after, never created again. Held with `flock` |
| `slots/<n>.ref` | `Init`, once | A second name (hard link) of `slots/<n>.lock`. It keeps the file's inode in use, with or without a holder |
| `slots/<n>.json` | `Admit` | History for people only: `holder`, `pid`, `since` of the last process admitted to slot `n`. Replaced by a rename at each admission, never written through, kept after `Release` and exit, and never read by the package. `Admit` finds `slots/` again from the folder before it writes it, and writes only if it is still the `slots/` it checked and holds the slot file it locked; otherwise it drops the slot and fails with `ErrSlotChanged`. Best effort: if the write itself fails (for example a folder at `slots/<n>.json`), `Admit` still admits, and there is no record of the new holder. It does not say whether the slot is held |
| `authorizations/<id>` | `Authorize` | The task that the ID authorized, and a newline. Its existence reserves the ID; after a failed write it may hold less |
| `tasks/<task>/ledger.jsonl` | `Authorize`, `Spend` | One event per line, below. The record |
| `tasks/<task>/budget.json` | `Authorize`, `Spend` | A snapshot of the ledger, below |

`settings.json`:

| Field | Type | Constraints |
| --- | --- | --- |
| `slots` | integer | 1 to 64. Runs that may work at the same time |
| `max_turns` | integer | 1 to 1000. The most turns that one authorization may grant |
| `max_revisions` | integer | 1 to 100. The most revisions that one authorization may grant |
| `slot_inodes` | array of integers | One per slot, distinct, not 0. The inode of `slots/<n>.lock` that `Init` created, at index `n` |
| `slot_tokens` | array of strings | One per slot, distinct, each 32 lowercase hex digits. The token that `Init` wrote into `slots/<n>.lock`, at index `n` |

`budget.json`: `task`, `authorization` (the grant in force), `by`, `limits`
(`turns`, `revisions`) and `used` (`turns`, `revisions` spent under this
grant).

An event of `ledger.jsonl`:

| Field | Type | Required | Constraints |
| --- | --- | --- | --- |
| `at` | string | yes | RFC 3339 time in UTC, ending in `Z`. Any other value is `ErrCorrupt` |
| `event` | string | yes | `authorized`, `spent` or `rejected` |
| `task` | string | yes | The task |
| `authorization` | string | yes | The grant: new for `authorized`, the one in force otherwise |
| `by`, `limits` | string, object | for `authorized` | Who authorized, and what the grant gives |
| `kind` | string | for `spent`, `rejected` | `turn` or `revision` |
| `used` | integer | for `spent`, `rejected` | The count after a spend; the count that was refused at |
| `limit` | integer | for `spent`, `rejected` | The limit of that kind |
| `pid` | integer | yes | The process that wrote the event |

```json
{"at":"2026-12-18T12:00:00Z","event":"authorized","task":"synthetic-task-1","authorization":"synthetic-auth-1","by":"owner (synthetic)","limits":{"turns":2,"revisions":1},"pid":4242}
{"at":"2026-12-18T12:00:00Z","event":"spent","task":"synthetic-task-1","authorization":"synthetic-auth-1","kind":"turn","used":1,"limit":2,"pid":4242}
{"at":"2026-12-18T12:00:00Z","event":"rejected","task":"synthetic-task-1","authorization":"synthetic-auth-1","kind":"turn","used":2,"limit":2,"pid":4243}
```

## Rules

- `Init` with the settings of an existing folder succeeds. `Init` with other
  settings fails with `ErrSettingsMismatch` and changes nothing. Of
  concurrent `Init` calls with different settings, exactly one wins, and
  only it creates slot files: `Init` calls run one after the other under the
  folder's lock. An `Init` that crashed before it wrote `settings.json` can
  leave slot files; the next `Init` takes those it needs. `Open`
  takes the settings of the folder. A value out of range, an unknown field
  or data after the value is an error. The package reads no environment
  variable.
- The first `Init` creates `slots/0.lock` to `slots/<slots-1>.lock`, writes
  a new random token into each, gives each the second name `slots/<n>.ref`,
  and records their inodes and tokens in `settings.json`, in one step with
  the settings. A slot file left by an `Init` that crashed is taken only if
  it is a plain file with one name, or with its second name only, and holds
  nothing or a token (`ErrUnsafePath` otherwise); an empty one gets a token,
  one with a token keeps it. A second name that is another file fails
  `Init` with `ErrSlotChanged`. A later `Init` or `Open` creates and writes
  no slot file and no second name.
- `Init` commits `settings.json`, then gives it the second name
  `settings.ref`. `settings.ref` is the evidence that an `Init` completed,
  independent of `settings.json` and of `slots/`. While it exists, a
  missing `settings.json` fails `Init` (with any settings) and `Open` with
  `ErrSettingsChanged`, and nothing is created, even if `slots/` is gone
  too: a live holder may still hold a slot that the lost settings
  described. Restore `settings.json` as a second name of `settings.ref`
  after every run has stopped, or start a new folder. `Admit` requires
  `settings.json` and `settings.ref` to be one plain file with exactly these
  2 names, the one this `Bounds` read (`ErrSettingsChanged`, or
  `ErrUnsafePath` for a third name), so no slot is ever held before
  `settings.ref` exists. A folder without either name has therefore never
  admitted anyone: it is new, or its first `Init` crashed before the
  commit, and `Init` provisions it. An `Init` that crashed between the two
  names leaves `settings.json` alone; `Open` and `Admit` refuse it until
  `Init` runs again and adds `settings.ref`. An `Init` that crashed after it
  linked `settings.json` and before it removed its temporary name
  (`settings.json.<16 hex>.tmp`) leaves that second name; the next `Init`
  removes it, only if it is the only such name and the same file, and then
  adds `settings.ref`. Any other second name fails `Init` with
  `ErrUnsafePath`. `Open`, like `Admit`, accepts only the committed
  settings: `settings.json` and `settings.ref` must be one file with exactly
  2 names, so a `settings.json` replaced by another file, even a valid one
  with higher limits, fails `Open` with `ErrSettingsChanged`, and no handle
  can grant more than the committed caps. A person who removes both names
  removes the evidence; the package cannot tell that from a new folder.
- `settings.sum` commits to the content of `settings.json`. An edit in
  place keeps the inode and both names, so only the digest shows it.
  `Init` writes `settings.sum` (replacing one left by a crashed `Init`)
  before it commits `settings.json`. `Open`, a repeated `Init` (before it
  adds a missing `settings.ref`, too) and every `Admit` read `settings.json`
  again and refuse it with `ErrSettingsChanged` unless its SHA-256 equals
  the one in `settings.sum` and that of the content the handle read. A
  missing `settings.sum`, or one that holds no SHA-256, is
  `ErrSettingsChanged`; one with a second name is `ErrUnsafePath`. A person
  who edits both files to agree changes the committed settings; the
  package cannot tell.
- A process holds slot `n` while it holds an exclusive `flock` on the file
  that `Init` created for it. `Admit` first checks every slot: `slots/<n>.lock`
  and `slots/<n>.ref` must be one plain file with exactly these 2 names,
  with the inode in `slot_inodes`, on the file system of `settings.json`,
  holding exactly the token in `slot_tokens` and a newline. If
  a name is missing, renamed, moved or replaced, or the token differs, `Admit` admits nobody and
  fails with `ErrSlotChanged` (`ErrUnsafePath` for a symbolic link, a third
  name or a special file), in every process and after every reopen, with or
  without a holder, until the original names are back. A live holder may
  still lock a file that was moved, and `Admit` cannot see it. A reused
  inode number cannot fool the check: while `slots/<n>.ref` exists it keeps
  the original inode in use, so no other file gets its number; and after
  both names are gone, a replacement that got the number of the freed
  original, even with both names, lacks its token. The token guards against
  a file that was replaced or recreated, not against a person who copies
  the token from `settings.json` on purpose.
- `Admit` then takes the lowest free slot, or fails with `ErrBusy` at once.
  The slot is free after `Release`, after its holder exits and after its
  holder is killed, and not before, whatever any file says. A caller may
  drop its `*Slot` without `Release` and rely on its exit: the package keeps
  every admitted file in a process-wide registry until `Release`, so garbage
  collection never closes it and drops the `flock` early. A child of the
  holder does not hold the slot. The slot file is opened read only; `Admit`
  and `Release` never write it. `Release` only closes the descriptor, so a
  name the file got after `Admit`, inside the folder or outside it, keeps its
  content.
- `by` holds 1 to 256 bytes (`MaxBy`) of valid UTF-8 without control
  characters. With that bound, the largest `budget.json` stays far below the
  64 KiB that the package reads; a larger `settings.json` or `budget.json`
  is an error, never cut short.
- `Authorize` first checks the task's state, then refuses the ID
  (`ErrAuthorizationUsed`) if the ledger of any task holds a grant of it,
  then creates `authorizations/<id>` exclusively (`ErrAuthorizationUsed` if
  it exists, for any task), then appends the `authorized` event, then replaces
  `budget.json`. Creating `authorizations/<id>` reserves the ID. The grant
  counts once its event is in the ledger; until then the old grant stays in
  force. A failure before the reservation (bad input, a state that does not
  hold together, an unsafe path in the task's folder) leaves the
  ID free. A failure after the reservation (while writing the task into
  `authorizations/<id>`, or before the ledger event) grants nothing and
  leaves the ID used up: the file is never removed. The ledgers are the durable history of grants: an ID stays used
  even if its file is removed. `Authorize` reads every task's ledger for
  this, and a ledger line that does not decode, or an entry of
  `tasks/` that is not a task ID, fails it with `ErrCorrupt`. A ledger that
  does not end in a newline is never read as if its last line were absent:
  if another call holds that task's lock, it may be appending, and
  `Authorize` fails with `ErrLedgerBusy` (try again); otherwise `Authorize`
  reads it again under a shared lock, and a partial last line is
  `ErrCorrupt`. Either way it writes no reservation and no grant. It never
  waits for another task's lock, so two `Authorize` calls cannot deadlock.
- `Authorize` calls run one after the other, across processes, from the
  scan of the ledgers to the grant in the ledger: after the task's lock,
  each takes an exclusive `flock` on the folder itself, the lock that `Init`
  takes too (`Init` takes no task lock, so this cannot deadlock). Right
  before it appends the `authorized` event, and again after, `Authorize`
  checks that `authorizations/<id>` still names the task. If the
  reservation was lost, it fails with `ErrCorrupt`. Before the append it
  writes no grant; after it, the ledger holds a grant without its file,
  which every later call on the task refuses with `ErrCorrupt`.
- `Spend` checks the task's state. Without a grant it fails with
  `ErrNotAuthorized`. When `used` of the kind equals its limit, it appends a
  `rejected` event and fails with `ErrExhausted`. Otherwise it appends a
  `spent` event, replaces `budget.json`, and only then returns. Any error
  means: do not do the work.
- Checking the state: every ledger event must be valid and follow from the
  one before (a new ID for each grant, limits within the settings, counts
  that go up by one, a rejection only at the limit). `authorizations/<id>` of
  every grant in the ledger, not only the one in force, must exist and name
  the task. `budget.json` must equal the state
  after the whole ledger, or, after a crash between the ledger and
  `budget.json`, the state before its last event; then the call completes
  `budget.json`, after all the checks above. Anything else fails with `ErrCorrupt` and changes nothing,
  until a person repairs the folder.
- Two processes that spend on one task at the same time never spend more
  than the limit together. A crash never lowers `used`.
- No write leaves the folder. The package refuses (`ErrUnsafePath`) a
  symbolic link, a FIFO or anything but a plain file or folder where it reads
  or writes, and a file with a second name (a hard link) where it writes and
  at a slot file. It
  opens files without blocking and never truncates on open. Temporary files
  get random names and are created exclusively. Task and authorization IDs
  must match `^[a-z0-9][a-z0-9._-]{0,63}$`.

## Evidence for five unattended tasks

Roadmap phase 3 is done when 5 tasks are delivered without a person. When
the package is wired in, collect this evidence for each of the 5 tasks. Each
task needs its own authorization by a person.

1. Before the task starts, a person authorizes it with a new ID, their name
   in `by`, and limits. Each task gets a different ID: the folder refuses to
   use one ID for two tasks.
2. After the task ends, call `Evidence(task)`. It fails if the ledger,
   `budget.json` and the authorization files disagree. Copy
   `tasks/<task>/ledger.jsonl`, `tasks/<task>/budget.json` and
   `authorizations/<id>` of every `authorized` event in the ledger (the
   first grant and each renewal) into the record of the task.
3. Check the ledger. The first event is `authorized` with the ID from step 1
   and the limits the person gave. Every `spent` event has `used` at or
   below `limit`, and `limit` equals the limit of that kind in the grant in
   force (the last `authorized` event before it). Turns and revisions are
   counted apart: a `rejected` event of one kind may be followed by more
   rejections and by `spent` events of the other kind under the same grant.
   The next `spent` event of the rejected kind must come after a later
   `authorized` event with a new ID: a renewal by a person.
4. Check that each `authorized` event's ID has its file in
   `authorizations/`, naming that task, and that no ID appears in two
   tasks' ledgers. The 5 tasks start with 5 different IDs.

`TestEvidenceOfFiveTasks` in `bounds_test.go` runs the same checks on
synthetic tasks: each authorization file and its task, each event field by
field, and each spend's result. It logs each task's ledger with `go test
-v`. `TestEvidenceAfterRenewal` checks steps 2 to 4 on a task whose turns
run out, that is rejected twice, spends a revision under the same grant and
spends turns again only after a renewal, and shows that the check refuses a
turn spent after a rejection without one.

## Tests

`bounds_test.go` covers settings, boundaries of limits and IDs, recovery
after a crash between the ledger and `budget.json`, failed renewals across a
restart (one that fails before the ID is reserved and leaves it free, one
that fails after and uses it up), a second spend that waits for the first
while the old layout's lock file is replaced (exactly one spend of a
one-turn budget succeeds), a task folder replaced while a call waits, slot
files that are swapped, missing or replaced, replacements that carry the
recorded inode number (set by the test, so it does not depend on the file
system's allocator), the identity check itself with synthetic `stat`
results (other file system, other inode, 1 or 3 names), Admit and Release that leave a slot file's content alone, a
dropped `*Slot` that stays held through repeated garbage collection (`TestDroppedSlotSurvivesGC`), a changed token,
a recreated pair of names with the recorded inode number after both
originals were removed (after reopen and `Init` again), slot files left by
a crashed `Init`, a task folder and its files moved to a new folder at the
same name after the budget was loaded and after the event was appended (no
ledger is created in the old folder, the call fails and the one-turn grant
is spent at most once), malformed state including invalid and non-UTC
times and times outside the RFC 3339 grammar (a one-digit hour, a comma before the fraction), settings lost
after `Init` against a crash before and between the two names of the settings (`TestInitAfterCrashBeforeCommit`: a replaced
`settings.ref` or `settings.json` and a third name are refused), a same-length edit of `settings.json` in place that
raises `max_turns` (`TestInPlaceSettingsEdit`: `Open`, `Init` and `Admit` refuse it and nothing is written), a
reservation removed while a second handle authorizes another task with the same ID (`TestGrantOwnerLostBeforeAppend`:
the second call waits for the folder's lock, the first fails with `ErrCorrupt`, exactly one ledger grants the ID), a ledger whose final newline was removed after its
authorization file was lost and a ledger that another call is still appending to (no second grant and no reservation for
another task), symbolic links, FIFOs and hard links in the folder,
symbolic links in the folder's path, grant history that outlives a removed
authorization file, the bound on `by`, concurrent `Init` (one winner, and
only its slot files), and a folder
replaced after `Open`. `process_test.go`
starts the test binary again as helper processes (`harness_test.go`): a CLI
and a service that race for one slot, exit, are cancelled or are killed, a
holder that drops its `*Slot` and collects garbage while a contender tries
(`TestDroppedSlotHeldUntilExit`: busy until the holder exits), a
live slot file that is renamed away and replaced (no process, reopened
folder or new `Init` admits anyone until the original is back), `settings.json`
moved away, alone or with `slots/`, while a process holds the only slot (`Init`
with the same or more slots, `Open` and `Admit` are refused and nothing is
created; the holder keeps its slot once the files are back), a release
after the slot file got a hard link outside or was moved outside (both keep
their content), an `Authorize` whose write into `authorizations/<id>` fails
under a 1-byte file size limit (the ID stays used up), and
processes that spend one budget across restarts, after a SIGKILL and at the
same time. Helpers get synthetic data, an empty `HOME`, `TMPDIR` and working
folder, and only `PATH` from the parent's environment.
