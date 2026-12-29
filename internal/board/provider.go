package board

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Provider is the seam between the UI and the task store — the port; the
// adapters live in internal/store (furrowstore for the real CLI/JSON store,
// memstore for the fixture).
//
// The division of labour: the MODEL owns the optimistic local apply — it
// mutates the Board() snapshot through the same furrow-semantics helpers
// (MoveTo, Close, ToggleCheck, SetBody) on the UI thread — and a Persist*
// method only records that already-applied change in the backing store.
// Persists run OFF the UI thread, inside a tea.Cmd, so a provider must never
// mutate a Board it has handed out: Reload builds a fresh one and swaps.
type Provider interface {
	// Board returns the current snapshot. The model mutates it optimistically
	// on the UI thread; the provider treats handed-out boards as frozen.
	Board() *Board

	// Reload re-reads the backing store into a fresh Board. For the mock the
	// backing store is the fixture, so a reload discards session edits —
	// except a quick add, which the fixture keeps so it does not lie about
	// the add having happened.
	Reload() error

	// Sync runs the store's git sync (commit, pull --rebase, push) and
	// reports what it published (SyncReport). A provider without a store
	// returns an error.
	Sync() (SyncReport, error)

	// Query evaluates a furrow -q expression against the store and returns
	// the matching task ids ("" matches everything). The grammar's one
	// definition lives furrow-side (t-ehk7); ridge passes the string through
	// and intersects the ids with its own Board() snapshot. All-or-nothing:
	// a query furrow refuses returns an error and NO ids.
	Query(q string) ([]string, error)

	// Live reports whether persists land in an external store whose truth
	// can drift from the in-memory board. The model reconciles (re-reads)
	// after its persist queue drains only when this is true — reconciling the
	// mock would just revert the session's own edits.
	Live() bool

	// PersistMove records id's already-applied placement: the lane plus at
	// most one anchor. beforeID wins when both are set; both empty means the
	// task is the lane's only card. The report carries what the store did
	// beyond the placement: the neighbours it renumbered, and — when the lane
	// is the done lane and the task carried a rule — the series it advanced.
	PersistMove(id, lane, beforeID, afterID string) (MoveReport, error)

	// PersistDone records id's already-applied close. The report is non-nil
	// only when the task carried a repeat rule: furrow then wrote the next
	// occurrence in the same write, and the report is the only place its id
	// exists until the re-read (the card itself lands with the reconcile).
	PersistDone(id string) (*RepeatReport, error)

	// PersistCheck records checklist item i's already-applied state. done is
	// the state AFTER the local toggle, so the write is idempotent.
	PersistCheck(id string, i int, done bool) error

	// ReadBody is id's record as the store holds it NOW — a task's or a
	// box's, the two sharing bodies/ — for the one gesture that must not
	// start from the loaded snapshot: `e` hands $EDITOR this text and fences
	// its save on it, since a `furrow note` from another session between the
	// load and the save was otherwise replaced wholesale (t-2wa3). A local
	// file read on the real store, no furrow process, so it may run on the
	// UI thread. An id the store does not hold is furrow's not-found.
	ReadBody(id string) (string, error)

	// PersistBody records id's already-applied body replacement. body is
	// non-empty after trimming: furrow refuses an empty replacement (a body
	// is never cleared, exit 2), and Board.SetBody mirrors that refusal
	// before anything queues. id may name a BOX: furrow's edit takes either
	// entity ("both entities' prose lives in the one bodies/ directory"),
	// and Board.SetEpicBody is that half — PersistNote takes a box id the
	// same way (AppendEpicNote).
	PersistBody(id, body string) error

	// PersistFields records id's already-applied metadata edit. The whole
	// patch lands in ONE `furrow set` write — title, repos and refs
	// included (they are `set` flags since furrow v11).
	PersistFields(id string, p FieldPatch) error

	// PersistNote records an already-applied note append: one paragraph added
	// to the body with Updated stamped, `furrow note`'s contract. The local
	// half is Board.AppendNote, which already refused an empty text — or
	// Board.AppendEpicNote: id may name a box (PersistBody says why).
	PersistNote(id, text string) error

	// PersistCheckAdd records an already-appended checklist item.
	PersistCheckAdd(id, text string) error

	// PersistCheckRm records checklist item i's already-applied deletion.
	PersistCheckRm(id string, i int) error

	// PersistCheckReword records checklist item i's already-applied rewording.
	PersistCheckReword(id string, i int, text string) error

	// PersistDepAdd records id's already-applied dependency on dep. The
	// acyclic/exists rules are furrow's; the local apply (Board.DepAdd) only
	// mirrors them, so a refusal here still rolls the board back.
	PersistDepAdd(id, dep string) error

	// PersistDepRm records id's already-applied dependency removal.
	PersistDepRm(id, dep string) error

	// Revisit is `furrow revisit -q <q>`: the open tasks worth a fresh
	// judgment, each with furrow's reasons. The signals (no-repo, value/effort
	// unset, stale, dep-done) and the staleness window are furrow's — ridge
	// never derives one of its own, exactly as Query never parses. q ANDs
	// the same -q language onto the flagged set ("" = every flagged task);
	// like Query it is all-or-nothing, so a refused q returns an error and
	// no rows.
	Revisit(q string) ([]Revisit, error)

	// Add creates a task in the store and returns its id. Unlike the
	// Persist* family this is NOT the record of an applied edit: the store
	// owns id assignment, so the model waits for the id and re-reads instead
	// of applying optimistically (a single add measures ~57ms). Both
	// adapters run o.Validate() themselves — the UI refuses first for the
	// modal's sake, but a future caller must not be able to slip a comma'd
	// dep or an empty ref past the flag layer by skipping the modal.
	Add(title string, o AddOptions) (id string, err error)

	// epic writes: store-first, NOT the Persist* contract
	//
	// The store-first members are exactly: Add, the six Epic* methods
	// below, the three sweep writes (Archive, Unarchive, Tidy) and the two
	// withdrawals (Remove, EpicRemove). Every other write is
	// Persist*-shaped. (glossary.md points here for the list — a copy of it
	// there once omitted two of them.)
	//
	// The Persist* family records a change the model already applied to the
	// board on the UI thread. The epic family deliberately does not join it:
	// what an epic write MEANS is furrow's, not ridge's — a move into the
	// active lane is refused past the repo's limit, add invents the id, and
	// Done/Total/Stuck/OpenDeps/Repos are all derived furrow-side. Mirroring
	// any of that locally is the front-end logic this repo exists to not have.
	//
	// So these writes apply NOTHING locally: they ride the same strictly-serial
	// queue (ordering and the quit-flush still hold), and the board converges
	// on the re-read that follows the drain. A refusal therefore needs no
	// rollback — there is no optimistic half to undo — but the queue must still
	// re-read when an earlier store-first write in the same drain LANDED, or
	// that write stays invisible until the next reload (persist.go).

	// EpicAdd creates a box in the lane new boxes enter and returns its id.
	// Never active on creation: opening one is a separate deliberate act
	// (EpicMove). A box has no repo until a task filed under it names one.
	EpicAdd(title string, o EpicAddOptions) (id string, err error)

	// EpicSet writes one metadata edit; everything in the patch lands in ONE
	// `furrow epic set`. An empty patch is refused rather than sent: furrow
	// answers exit 2 ("needs at least one change") and a no-op that reports a
	// store error is worse than one that reports nothing.
	EpicSet(id string, p EpicPatch) error

	// EpicMove moves the box to lane, one of Board.EpicLanes: what the move
	// means — open for work, park, make permanent, close, reopen — is the
	// lane's role. note is furrow's --note, who asked and why: it ends the
	// line the move leaves in the box's own body, which is how a switch stays
	// visible to the next session. "" omits the flag.
	//
	// The one lane this is not for is the done lane: finishing a box is
	// EpicDone. furrow answers both the same way (EpicMoveReport).
	EpicMove(id, lane, note string) (EpicMoveReport, error)

	// EpicDone closes the box as finished: it moves to the board's done lane,
	// and gives up its active slot with it when it held one. It is not a
	// one-way door: the read serves closed boxes, so the box stays on the
	// board for EpicMove to bring back.
	//
	// furrow does NOT refuse a box with open members, here or on a move to
	// another closed lane. Closing one is a judgement, not an error, so the
	// caller owes the user the count before the keystroke (Board.OpenMembers,
	// the same set furrow discloses after) rather than trusting a refusal
	// that will not come.
	EpicDone(id string) (EpicMoveReport, error)

	// EpicDepAdd makes id wait on dep ("open this box after that one closes").
	// Acyclic and idempotent furrow-side.
	EpicDepAdd(id, dep string) error

	// EpicDepRm removes the edge. The dep need not resolve on this board — a
	// closed or archived box leaves a removable edge behind, which is exactly
	// the removal that matters.
	EpicDepRm(id, dep string) error

	// the sweep: furrow's maintenance passes (sweep.go)
	//
	// SweepPreview is the read: `archive` dry-run, `tidy` preview and the
	// archive store, over the WHOLE board (--all-repos, like load). Every
	// candidate is furrow's; a refused read returns an error and no Sweep.
	SweepPreview() (Sweep, error)

	// Archive retires exactly ids (`furrow archive <ids> --yes`). Store-first.
	// Each id must be a done-lane task or furrow refuses the whole write
	// (exit 2, nothing moves). The list is never empty — an adapter refuses
	// that before exec (ValidateSweepIDs), because the id-less form is the
	// aged sweep.
	Archive(ids []string) error

	// Unarchive restores exactly ids from the archive store, all-or-nothing,
	// back to the done lane as they were (`furrow unarchive`; no --yes,
	// restoring destroys nothing). Store-first. Never empty (ValidateSweepIDs).
	Unarchive(ids []string) error

	// Tidy prunes one class (`furrow tidy <class> --yes`). Store-first. The
	// whole class goes — furrow has no per-edge form — so the caller owes the
	// user the count before the keystroke.
	Tidy(class TidyClass) error

	// the withdrawals: `furrow rm` / `furrow epic rm` (remove.go)
	//
	// Remove is `furrow rm <ids>`. Apply=false reads the preview — the dry
	// run: the targets as they are, what still points at them, what happens
	// to their assets. Apply=true deletes (`--yes`). Force is `--force`:
	// on the apply it severs the references instead of furrow refusing over
	// them; on the dry run it is what makes a referenced target answer at
	// all — furrow refuses the plain dry run of one exactly as it refuses
	// the plain apply (kind `referenced`, exit 2; measured on furrow dev
	// 2026-09-27), so the gate reads its preview with Force set. Store-
	// first. Never empty (ValidateSweepIDs). The report is furrow's, preview
	// and apply alike; ridge re-derives none of it.
	Remove(ids []string, o RemoveOptions) (RemoveReport, error)

	// EpicRemove is `furrow epic rm <id>`, the same contract over one box:
	// its references are its members, the boxes whose deps name it and the
	// live [[e-…]] links in other bodies; Force unfiles, drops and de-links.
	EpicRemove(id string, o RemoveOptions) (RemoveReport, error)
}

// RepeatReport is furrow's series report on a close — the `repeat_report`
// key of a `done`/`set --lane <done> --json` envelope. The field names are
// furrow's own Go names (its JSON says occurrence, lapsed). Created names the
// successor; "" says the series ended (the rule's COUNT/UNTIL was spent) and is
// the ONLY thing that does. Start and Due are the dates the successor carries,
// and either may be zero: a series counts from a due or from a start. Skipped
// counts the occurrences that lapsed between the settled one and the close.
// Settled is the board-calendar day a bare-date series settled through when
// that is later than the closed occurrence's own day, zero otherwise.
// The words that render it are the ui's (repeatLine); the port only carries
// the facts, exactly as it carries Revisit's reasons.
type RepeatReport struct {
	Created string
	Start   time.Time
	Due     time.Time
	Skipped int
	Settled time.Time
}

// MoveReport is what PersistMove hands back besides its error.
type MoveReport struct {
	// Renumbered is the neighbours the store renumbered when the
	// sparse-priority gap was exhausted (ids). The model already respaced the
	// same lane locally, so today nothing reads it beyond tests.
	Renumbered []string
	// Repeat is non-nil when the placement CLOSED a recurring task — a move
	// into the done lane is `furrow set --lane done`, which advances the series
	// exactly as `done` does.
	Repeat *RepeatReport
}

// Revisit is one `furrow revisit --json` row: a task and why it surfaced.
// Reasons keep furrow's order (`furrow vocab revisit-codes` for the codes).
type Revisit struct {
	ID      string
	Reasons []RevisitReason
}

// RevisitReason is one revisit signal as furrow reports it: a code from the
// closed vocabulary and its human detail.
type RevisitReason struct {
	Code   string
	Detail string
}

// EpicAddOptions is a new box's inherited context — the same
// filtered-metadata inheritance rule quick add follows. No repo: a box has the
// repos its tasks name, and a new one has no task.
type EpicAddOptions struct {
	Goal   string
	Labels []string
}

// EpicPatch is one `furrow epic set` write. nil/empty means "untouched"; a
// pointed-to zero clears (--clear-goal is furrow's clear).
//
// Title has no clearing form on purpose: `epic set --title ""` is exit 2
// ("epic title must not be empty"), so an empty rename is refused upstream.
type EpicPatch struct {
	Title     *string
	Goal      *string
	AddLabels []string
	RmLabels  []string
	SetMeta   map[string]string
	RmMeta    []string
}

// Empty reports whether the patch would send `furrow epic set` with no change
// flag, which furrow refuses (exit 2). The check lives here rather than in the
// adapter so the UI can refuse the gesture before it queues a write.
func (p EpicPatch) Empty() bool {
	return p.Title == nil && p.Goal == nil &&
		len(p.AddLabels) == 0 && len(p.RmLabels) == 0 &&
		len(p.SetMeta) == 0 && len(p.RmMeta) == 0
}

// EpicPrevious is the "where to return" suggestion of a move out of the active
// lane: the open box, outside that lane, that was activated last and has room
// in a repo of this one. furrow computes it and never acts on it — activating
// remains the human's call — so ridge shows it and nothing more. The zero value
// means furrow named nobody.
type EpicPrevious struct {
	ID    string
	Title string
}

// SyncReport is `furrow sync --json`'s progress, the part a front-end owes
// the user. Complete is furrow's "nothing left behind" verdict — no pending
// body, no stash entry — which on the exit-0 path a provider reports means
// the board is fully published (a failed push exits non-zero, whatever
// complete then says, and reaches the caller as an error, never as a
// report), unless LocalOnly: a standalone board whose branch tracks no upstream
// is committed on this machine and pushed nowhere. Committed
// and Pending name bodies by task id: the ones this sync committed, and the
// modified ones left uncommitted, which reach no other machine until a sync
// names them (`furrow sync --include-body <id>`; why a body ridge wrote needs naming is
// furrowstore.Store.Sync's doc). Stash counts the autostash entries left in
// `git stash` instead of the working tree.
type SyncReport struct {
	Complete  bool
	LocalOnly bool
	Committed []string
	Pending   []string
	Stash     int
}

// EpicMoveReport is what `furrow epic move --json` and `furrow epic done --json`
// answer beyond their verdict.
type EpicMoveReport struct {
	// Previous is the where-to-return suggestion, for a box that left the
	// active lane or closed.
	Previous EpicPrevious
	// LeftOpen is furrow's open_members: the members still in a non-terminal
	// lane when the box closed, in furrow's read order. Only a move that closed
	// the box answers it — out of an open lane, into a closed one, which the
	// caller knows. For such a move a nil slice is the
	// wire's null — furrow could not read the board after the write — and the
	// caller says it could not look; an empty non-nil slice is the answer
	// "none". The two stay apart because an unreadable board rendered as
	// "nothing left open" is a false all-clear.
	LeftOpen []EpicOpenMember
}

// EpicOpenMember is one member a close left behind. Repeat is its recurrence
// rule, "" when it does not recur: closing a repeating member mints the next
// occurrence under the same CLOSED box, so its epic-closed warning returns
// every cycle until the live occurrence is re-filed.
type EpicOpenMember struct {
	ID     string
	Title  string
	Status string
	Repeat string
}

// AddOptions is quick add's inherited context — the GitHub Projects rule
// that a filtered view's metadata applies to the item it creates — plus the
// detail fields the modal's inline tokens carry (t-69v9), furrow add's
// --value/--effort/--due/--dep/--check/--ref. The zero value of every detail
// field means "omitted": an add has no clearing form, so 0/"" never reaches
// the flag. Bulk creation (`add --batch`) is deliberately NOT here — pasting many
// titles is the CLI's job, not a modal's.
type AddOptions struct {
	Lane  string // "" = the store's default lane
	Label string // one inherited label
	Epic  string // e- id
	Repo  string // owner/repo or unique short name; "" = the board's auto-attach

	Value  int      // 1..5; 0 = unset
	Effort int      // 1..5; 0 = unset
	Due    string   // furrow date form incl. the +1d offset; "" = no promise
	Repeat string   // recurrence spelling, verbatim (--repeat); needs Due — the series counts from it (a start would do for furrow, but an add here has none)
	Deps   []string // t- ids; existence/acyclicity stay furrow's rules
	Checks []string // unchecked checklist items, text verbatim
	Refs   []string // free text, verbatim (pflag StringArray since furrow #317); "" refused

	// Draft creates the task with NO repo attached — furrow's `add --draft`,
	// which also suppresses the board's auto-attach. It conflicts with Repo
	// (furrow refuses `--draft` with `-r`), and Validate mirrors that refusal.
	Draft bool
}

// Validate refuses an AddOptions the flag layer would mangle or furrow would
// refuse — BEFORE the modal closes, so the typed line survives as a
// still-open modal instead of a refusal round trip. Due goes through the same
// ParseDue mirror SetFields uses and refs through the same empty check; the
// estimate check is furrow's own range (`--value 9` is exit 2), with 0 for "none
// given".
func (o AddOptions) Validate() error {
	if o.Draft && o.Repo != "" {
		return fmt.Errorf("draft conflicts with repo %q — a draft attaches no repo", o.Repo)
	}
	for _, v := range []int{o.Value, o.Effort} {
		if v < 0 || v > 5 {
			return fmt.Errorf("estimate %d: want 1..5", v)
		}
	}
	if o.Due != "" {
		if _, err := ParseDue(o.Due); err != nil {
			return err
		}
	}
	if o.Repeat != "" {
		// furrow's two refusals for the flag (measured on v6.0.0 and dev):
		// a blank rule, and a rule with no date to count from — a --due, the
		// only date an add here carries. The
		// spelling itself is not checked here — the grammar has one home.
		if strings.TrimSpace(o.Repeat) == "" {
			return fmt.Errorf("repeat: needs a rule (weekly, every 2 weeks on mon,thu, …)")
		}
		if o.Due == "" {
			return fmt.Errorf("repeat %q needs a due — the date of the first occurrence is what the rule counts from", o.Repeat)
		}
	}
	for _, d := range o.Deps {
		if d == "" {
			return fmt.Errorf("dep: needs a task id")
		}
		// --dep is still a pflag CSV StringSlice (cmd_add.go on dev 82b181b;
		// --ref stopped being one in furrow #317): a comma'd id would SPLIT
		// silently and a bare `"` is pflag's own exit-2 parse error.
		if strings.ContainsAny(d, `,"`) {
			return fmt.Errorf("dep %q: `,` and `\"` cannot ride furrow's CSV flag parsing", d)
		}
	}
	for _, c := range o.Checks {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("check: needs text")
		}
	}
	for _, r := range o.Refs {
		if err := validateRef(r); err != nil {
			return err
		}
	}
	return nil
}

// FieldPatch is one already-applied metadata edit. nil means "untouched";
// the zero value of a pointed-to field means "clear" (furrow --clear-value /
// --clear-effort / --clear-due / --clear-epic).
type FieldPatch struct {
	Value     *int // 1..5; 0 clears
	Effort    *int // 1..5; 0 clears
	AddLabels []string
	RmLabels  []string
	Epic      *string // e- id; "" unfiles
	Due       *string // furrow date forms incl. the +1d snooze; "" clears
	// Repeat is a recurrence spelling as typed (--repeat); "" drops the rule
	// (--clear-repeat). The grammar is furrow's; the refusals, SetFields'.
	Repeat   *string
	Title    *string
	AddRepos []string // full owner/repo
	RmRepos  []string
	// Refs are a SEQUENCE, not a sorted set like labels: furrow appends adds
	// at the end and keeps the order given. Add is idempotent, Rm is
	// exact-match and a no-op on an absent ref (measured on dev 60074b8).
	// The form is free text (file:line or URL) and reaches furrow verbatim,
	// `,` and `"` included — --add-ref/--rm-ref are pflag StringArrays since furrow
	// #317 (measured on dev 82b181b). SetFields refuses only an empty add.
	AddRefs []string
	RmRefs  []string
}

// The three pieces of -q knowledge ridge holds, kept beside the port that
// passes -q through so "ridge holds no query grammar" (CLAUDE.md) stays true
// to within this block. All three were measured against the real furrow
// binary, and none is derivable from anything furrow exports — a `furrow
// q quote` would delete the first two (filed toward furrow, e-vakm); the
// third would need furrow to export its tokenizer.

// QTerm spells one field:value term. The value is wrapped in double quotes
// when it holds a character the lexer would not take as part of it: ASCII
// whitespace splits terms (a bare `label:needs review` becomes TWO terms —
// exit 0, empty result, no warning), a comma OR-splits (`label:a,b` answers a
// BROADER query), a single quote opens a quoted run, and every other Unicode
// space (U+3000, NBSP) is refused outright. Quoting suppresses each. A value
// QSpellable refuses cannot be spelled at all: refuse it before it reaches here.
func QTerm(field, value string) string {
	if strings.ContainsAny(value, ",'") || strings.ContainsFunc(value, unicode.IsSpace) {
		return field + `:"` + value + `"`
	}
	return field + ":" + value
}

// QSpellable reports whether a value has a -q spelling at all: the quoting
// has no escape, so a value containing a double quote has none.
func QSpellable(value string) bool { return !strings.Contains(value, `"`) }

// QFields cuts a typed query on the lexer's separators — space, tab, CR and
// LF, and nothing else (measured against furrow, whose lexer names exactly
// these four). U+3000, NBSP and every other Unicode space separate nothing:
// furrow refuses a bare one, and inside quotes it is part of the value, which
// strings.Fields would cut (t-j39t). Quoting is NOT honoured: a quoted value
// with an ASCII space inside comes out as fragments, and each caller handles
// those as it already did.
func QFields(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\r' || r == '\n'
	})
}

// QAnd composes terms into one query: whitespace between terms is the
// lexer's implicit AND, so the parts are joined by a single space, empty
// parts dropped. Each part is trimmed with TrimSpace, which is wider than the
// lexer's separators: a U+3000 or NBSP at a part's edge goes too, where furrow
// would refuse the query. No value loses one, because a value holds one only
// inside quotes, and then the edge is the quote.
func QAnd(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " ")
}
