// Package board is the pure core: furrow's task model (Task, Lane, Board,
// EpicInfo), the dependency Graph derived from it, the Provider port the
// store adapters implement, and the two -q spelling facts a caller of that
// port cannot avoid (QTerm, QAnd). No I/O, no rendering, no globals beyond
// the test clock — everything here is deterministic and unit-testable.
package board

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// nowFn and zone are the ONE clock every package reads — the board, the UI
// and the fixture store alike, through Now and Zone — so a due parsed here
// and rendered there cannot compute its instant in one zone and its day in
// another (ui and memstore once carried a private copy each, pinned
// independently, so a test that froze one got a half-frozen clock: t-xy0c).
// Tests pin them through SetClock, never time.Local: time.Now reads
// time.Local from the runtime's timer goroutine, so a test writing it races
// with any timer still alive from an earlier test (measured under -race).
// nowFn is a plain var read on the UI thread only; a test must not pin it
// while a real tea.Program is running. The zone is two atomics because the
// store declares it (SetZone) from the load goroutine while the UI thread
// renders, and a test's pin (SetClock) has to outrank that declaration: a
// pin a later store construction could overwrite is not a pin (found by
// review — t-xy0c's half-frozen clock in a new shape).
var (
	nowFn    = time.Now
	declared atomic.Pointer[time.Location] // SetZone's
	pinned   atomic.Pointer[time.Location] // SetClock's; wins while set
)

// Now is the instant every overdue check, staleness window and relative
// stamp compares against.
func Now() time.Time { return nowFn() }

// Zone is the board's calendar: what ParseDue reads a bare day in, and what
// every date rendering formats an instant in. It is furrow's [due].timezone
// (SetZone), NOT the terminal's zone — a due furrow bound at 23:59:59 in
// Asia/Tokyo is the next day in Auckland, and furrow's own output keeps the
// board's day (t-kt2h). While no calendar is declared it is the process
// zone, which is furrow's fallback too.
func Zone() *time.Location {
	if loc := pinned.Load(); loc != nil {
		return loc
	}
	if loc := declared.Load(); loc != nil {
		return loc
	}
	return time.Local
}

// SetZone declares the board's calendar; nil = none declared. The store
// calls it on every load, so a changed [due].timezone takes effect at the
// re-read. A test pin in force (SetClock) outranks it until restored.
func SetZone(loc *time.Location) { declared.Store(loc) }

// SetClock pins the clock and the zone for a test; a nil argument keeps that
// half, and a z returning nil lifts the zone pin (the declaration is then in
// force). The returned func restores both. Not for product code.
func SetClock(now func() time.Time, z func() *time.Location) (restore func()) {
	prevNow, prevPin := nowFn, pinned.Load()
	if now != nil {
		nowFn = now
	}
	if z != nil {
		pinned.Store(z())
	}
	return func() { nowFn = prevNow; pinned.Store(prevPin) }
}

// priorityStep is furrow's sparse-priority spacing: reordering edits one
// integer field rather than renumbering a lane.
const priorityStep = 10

// ChecklistItem mirrors furrow's shard checklist entry.
type ChecklistItem struct {
	Text string
	Done bool
}

// Task mirrors the fields of a furrow task shard that ridge renders. Epics are
// NOT tasks: they are separate entities with lanes of their own (EpicInfo,
// EpicLane), and a task carries only its membership id in Epic.
type Task struct {
	ID           string
	Title        string
	Status       string // the lane
	Priority     int    // sparse, 10-step; order WITHIN the lane
	Value        int    // 1..5
	Effort       int    // 1..5
	Labels       []string
	Repos        []string
	Epic         string // e- id of the box this task is filed under ("" = unfiled)
	Deps         []string
	Refs         []string
	Checklist    []ChecklistItem
	Created      time.Time
	Updated      time.Time
	Closed       time.Time
	Start        time.Time // not to be started before this; zero = any time. Actionable reads it
	Due          time.Time // the deadline; zero = no promise
	Repeat       string    // furrow's compiled RRULE; "" = not repeating. A close consumes it (MoveTo mirrors that); never expanded here
	RepeatAnchor time.Time // the first occurrence: its due, or its start when it had none; present iff Repeat is
	Body         string
}

// shortRepo renders "akira-toriyama/vista" as "vista" for a narrow surface,
// and says how many more are attached rather than naming one and hiding the
// rest. Only a Task reaches it today; a box's row spells its repo with
// ShortRepoName directly, so there is no exported twin.
func shortRepo(repos []string) string {
	if len(repos) == 0 {
		return ""
	}
	r := ShortRepoName(repos[0])
	if len(repos) > 1 {
		return fmt.Sprintf("%s+%d", r, len(repos)-1)
	}
	return r
}

// ShortRepoName drops the owner from one "owner/repo": every surface narrow
// enough to shorten a repo list also has to shorten a single repo, and the two
// halves of that rule had drifted into four copies.
func ShortRepoName(repo string) string {
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		return repo[i+1:]
	}
	return repo
}

// ShortRepo is the task's own repo list, shortened.
func (t *Task) ShortRepo() string { return shortRepo(t.Repos) }

// CheckProgress counts the task's own checklist.
func (t *Task) CheckProgress() (done, total int) {
	for _, c := range t.Checklist {
		if c.Done {
			done++
		}
	}
	return done, len(t.Checklist)
}

// Lane is one column of the board.
type Lane struct {
	Name string
	Next bool // one of the lanes `furrow next` considers
	Done bool
	// Terminal is furrow's own `terminal` set (board --json): settled, not
	// open. IsTerminal reads it.
	Terminal bool
	// StartIgnored says a start date still ahead holds nothing back here: the
	// lane is in furrow's start_ignore_lanes (board --json). StartAhead reads it.
	StartIgnored bool
	WIP          int // 0 = unset. RENDERED, never enforced — GitHub Projects parity.
}

// DisplayName is the lane as a HUMAN reads it — "In progress", not the
// `in-progress` slug. Presentation only: Name stays the slug everywhere the
// model, the filter grammar and `furrow set --lane` are concerned.
func (l Lane) DisplayName() string {
	s := strings.ReplaceAll(l.Name, "-", " ")
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

// boardLanes is the lane vocabulary, in board order.
var boardLanes = []Lane{
	{Name: "inbox"},
	{Name: "backlog"},
	{Name: "ready", Next: true, WIP: 2},
	{Name: "in-progress", Next: true, StartIgnored: true, WIP: 1},
	{Name: "done", Done: true, Terminal: true, StartIgnored: true},
	{Name: "icebox", Terminal: true, StartIgnored: true},
}

// EpicLane is one lane of the board's [epic.lanes] and the roles furrow reads
// it by. The names, their number and their order are the board's own, so ridge
// asks a role and only ever PRINTS the name: a board that renamed every lane
// behaves the same. A lane with no role at all is legitimate — the recommended
// `shortlist` is one, and only its name tells it from the default lane.
type EpicLane struct {
	Name     string
	Default  bool // where a new box goes
	Active   bool // the boxes being worked: `furrow next` scopes to them
	Standing bool // the permanent boxes: exempt from the finish-shaped nags
	Done     bool // where `epic done` files a finished box; always Closed too
	Closed   bool // a box here is closed
}

// EpicRules is what `furrow board --json` says about epics: the lane
// vocabulary in listing order, and how many active boxes may use one repo.
type EpicRules struct {
	Lanes []EpicLane
	// MaxActivePerRepo is epic_max_active_per_repo; 0 = no limit.
	MaxActivePerRepo int
}

// fixtureEpicRules is what `furrow init` writes, the fixture board's epic half
// as boardLanes is its task half.
var fixtureEpicRules = EpicRules{
	Lanes: []EpicLane{
		{Name: "active", Active: true},
		{Name: "shortlist"},
		{Name: "someday", Default: true},
		{Name: "standing", Standing: true},
		{Name: "achieved", Done: true, Closed: true},
		{Name: "dropped", Closed: true},
	},
	MaxActivePerRepo: 2,
}

// FixtureEpicLane is a lane of the fixture's epic vocabulary by name, for the
// boxes memstore and the tests declare. An unknown name panics: it is a typo in
// this repo, never data.
func FixtureEpicLane(name string) EpicLane {
	for _, l := range fixtureEpicRules.Lanes {
		if l.Name == name {
			return l
		}
	}
	panic("no fixture epic lane " + strconv.Quote(name))
}

// EpicInfo is one epic entity as `furrow epic ls --json` reports it. Epics are
// board-level metadata rather than tasks: cards reference them by id
// (Task.Epic) and render the resolved title.
//
// The fields split three ways, and the split is the contract:
//
//   - Stored — Title, Goal, Labels, Meta, which `furrow epic set` writes. Body
//     is stored too, by `edit --body` / `note`, which take a box id as they
//     take a task's; SetEpicBody and AppendEpicNote are their optimistic
//     halves, and Updated is the stamp they advance.
//   - Lane — the box's whole state: worked on, parked, permanent, closed.
//     `furrow epic move` writes it. Read a role (Lane.Active, Lane.Closed),
//     never a name; a lane the board does not configure carries no role, which
//     is furrow's own reading of it: open, in no role. ClosedAt is only WHEN
//     the box entered a closed lane, never whether it is closed.
//   - Derived — Repos, SlotRepos, Done, Total, Stuck, OpenDeps,
//     WaitUntil/WaitTask. furrow computes these and ridge consumes them
//     verbatim; recomputing any of them here would be the front-end logic this
//     repo exists to not have.
//     A lane makes OpenDeps look re-derivable, and over this read it genuinely
//     is — measured, a dep is in open_deps exactly when it resolves to a box
//     that is not closed. Deriving it anyway would still be wrong: it would be
//     a SECOND rule, kept in step with `furrow epic show`'s deps by nothing but
//     attention. The fixture
//     tests assert the equivalence; the code does not implement it.
//     The one derivation kept is Board.OpenMembers: furrow computes the open
//     count (epicStats.Open) but serves it on no read, and the close gate
//     needs it BEFORE the write, so a contract test — not attention — holds
//     it to furrow's open_members. A furrow read serving `open` would retire
//     it.
//
// The two repo sets answer different questions, and no write names either:
// Repos is where the box BELONGS — all its tasks — and is what every surface
// that files or names a box by repo reads: a box whose tasks are all done
// still belongs to its repo. SlotRepos is what it is USING — its tasks that are
// not done, shelved or dropped — and is what counts against MaxActivePerRepo
// (Board.ActiveClash). A box with no task has neither.
//
// The read is `epic ls --all`, so the CLOSED population is on the board too.
// Without it a dep on a finished box is indistinguishable from a dangling id,
// and there is no closed box to move back out. WHICH boxes a surface shows is
// that surface's own call: Epics() is the open ones, EpicsAll() is everything,
// and the split is deliberate — see Epics().
//
// Deps is the epic-to-epic edge `furrow epic set --add-dep` records: "open this box
// after those close". It is INFORMATION, not enforcement — furrow itself
// warns and proceeds — so ridge renders it and gates nothing on it. OpenDeps
// is the subset still waiting (a dep on a closed epic is simply satisfied),
// and it is empty once nothing waits.
type EpicInfo struct {
	ID    string
	Title string
	Goal  string // the closing condition in one line; "" = none, and furrow does not lint that

	Lane     EpicLane
	ClosedAt time.Time // when the box entered a closed lane; zero while it is open

	Labels []string
	// Meta is the values of the keys the board defines in [meta], each as the
	// text `furrow epic set --meta key=<text>` takes: a string as it is, any
	// other JSON value on one line. What a key means and which type it takes are
	// the board's and furrow's to say.
	Meta map[string]string

	Repos     []string // the repos it belongs to, sorted
	SlotRepos []string // the repos it is using, sorted

	// Updated is the box's clock as furrow serves it: edit --body and note
	// stamp it.
	Updated time.Time
	// Body is the box's prose — the goal context and the line `epic move`
	// appends for each move — read from the store like a task's.
	Body string

	Done     int
	Total    int
	Stuck    bool
	Deps     []string
	OpenDeps []string
	// WaitUntil/WaitTask are furrow's `waiting {until, task}`: the earliest
	// date ahead that the box's unfinished tasks wait for — a parked task's
	// due, or a start — reported only when none of them can be worked on now.
	// Zero/"" when the box is not waiting; exclusive with Stuck by furrow's
	// own rule.
	WaitUntil time.Time
	WaitTask  string
}

// MetaKeys is the box's meta keys in sorted order. Map iteration is random, so
// every surface that renders or writes meta — the overlay's rows and the argv
// the adapter composes — has to agree on one order or the frame and the write
// both become nondeterministic.
func (e *EpicInfo) MetaKeys() []string {
	keys := make([]string, 0, len(e.Meta))
	for k := range e.Meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ActiveClash is why furrow would refuse to move id into the active lane: the
// first repo the box uses that is already at the limit, and the active boxes
// using it. "" when nothing stands in the way. It reads the served SlotRepos,
// Lane and limit; the rule stays furrow's to enforce, and the point is only to show
// the incumbents BEFORE the user tries, instead of letting furrow's refusal be
// the first news of them.
func (b *Board) ActiveClash(id string) (repo string, holders []string) {
	limit := b.epicRules.MaxActivePerRepo
	me := b.Epic(id)
	if me == nil || me.Lane.Active || limit == 0 {
		return "", nil
	}
	for _, r := range me.SlotRepos {
		holders = nil
		for i := range b.epics {
			if e := &b.epics[i]; e.Lane.Active && slices.Contains(e.SlotRepos, r) {
				holders = append(holders, e.ID)
			}
		}
		if len(holders) >= limit {
			return r, holders
		}
	}
	return "", nil
}

// Board is the in-memory task set. Lane membership is Task.Status and lane
// ORDER is Task.Priority — there is no separate ordering table to fall out of
// sync with, exactly as in a real furrow store.
type Board struct {
	tasks     []*Task
	lanes     []Lane
	epics     []EpicInfo
	epicsOpen []EpicInfo // the epics outside a closed lane, in the same order
	epicByID  map[string]*EpicInfo
	epicRules EpicRules
	writable  bool
	schema    string // furrow's schema_state; "" for the fixture
}

// NewBoard builds a fixture-lane board that is always writable.
func NewBoard(tasks []*Task, epics ...EpicInfo) *Board {
	b := &Board{tasks: tasks, lanes: append([]Lane(nil), boardLanes...),
		epics: epics, epicRules: fixtureEpicRules, writable: true}
	b.indexEpics()
	return b
}

// indexEpics builds the id index and the open subset from b.epics. Both are
// built ONCE per board rather than filtered per call: the slice panel rebuilds
// its rows every frame, and the board is rebuilt after every mutation anyway.
func (b *Board) indexEpics() {
	b.epicByID = make(map[string]*EpicInfo, len(b.epics))
	b.epicsOpen = make([]EpicInfo, 0, len(b.epics))
	for i := range b.epics {
		b.epicByID[b.epics[i].ID] = &b.epics[i]
		if !b.epics[i].Lane.Closed {
			b.epicsOpen = append(b.epicsOpen, b.epics[i])
		}
	}
}

// Epics is the OPEN boxes, in furrow's order. This is the default population,
// and widening it is a silent bug rather than a compile error: the task edit
// overlay picks a box to file under by INDEXING this slice, so a closed box
// slipped in here both offers a finished box as a destination and shifts every
// id after it. Surfaces that must see a closed box — resolving a dep, moving
// one back out — ask for EpicsAll.
//
// It is a precomputed COPY, so it does not alias Epic(id). The store swaps a
// fresh board in for every store-first epic write; the two optimistic box
// writes (SetEpicBody, AppendEpicNote) DO write through that
// pointer, and each re-indexes so this copy follows — a test that writes
// through it without re-indexing will not see its edit here.
func (b *Board) Epics() []EpicInfo { return b.epicsOpen }

// EpicsAll is every box the read served, open and closed, in furrow's order:
// the board's epic lane order, by id inside a lane, and a box in a lane the
// board does not configure last.
func (b *Board) EpicsAll() []EpicInfo { return b.epics }

// EpicRules is the board's epic vocabulary and limit.
func (b *Board) EpicRules() EpicRules { return b.epicRules }

// EpicLanes is the board's epic lanes, in its own order.
func (b *Board) EpicLanes() []EpicLane { return b.epicRules.Lanes }

// EpicLane resolves an epic lane by name, nil when the board configures none
// of that name.
func (b *Board) EpicLane(name string) *EpicLane { return b.epicRules.Lane(name) }

// Lane resolves an epic lane by name, nil when unknown.
func (r EpicRules) Lane(name string) *EpicLane {
	for i := range r.Lanes {
		if r.Lanes[i].Name == name {
			return &r.Lanes[i]
		}
	}
	return nil
}

// NewStoreBoard assembles a snapshot of a real furrow store: its own lane
// vocabularies (not the fixture's), the epic entities, and the write pre-flight
// from `furrow board`.
func NewStoreBoard(lanes []Lane, tasks []*Task, rules EpicRules, epics []EpicInfo, writable bool, schema string) *Board {
	b := &Board{tasks: tasks, lanes: lanes, epics: epics, epicRules: rules, writable: writable, schema: schema}
	b.indexEpics()
	return b
}

// Epic resolves an e- id to its entity, nil when unknown (a stale membership
// renders as the raw id rather than vanishing). It resolves CLOSED boxes too —
// that is what lets a surface say "closed" instead of guessing at a dep it
// cannot see.
func (b *Board) Epic(id string) *EpicInfo { return b.epicByID[id] }

// Writable reports the store's write pre-flight; a fixture board is always
// writable. False means furrow will refuse ordinary writes (schema gate).
func (b *Board) Writable() bool { return b.writable }

// SchemaState is furrow's own wording for the version gate ("current",
// "board-behind", ...), for the read-only warning.
func (b *Board) SchemaState() string { return b.schema }

// Neighbors reports the tasks around id in its own lane — the id AFTER it
// (the `--before` anchor) and the id BEFORE it (the `--after` anchor) — so a
// persist can reproduce an already-applied local placement in the store.
// Computed against the FULL lane, never the filtered view.
func (b *Board) Neighbors(id string) (beforeID, afterID string) {
	t := b.Task(id)
	if t == nil {
		return "", ""
	}
	lane := b.LaneTasks(t.Status)
	for i, x := range lane {
		if x.ID != id {
			continue
		}
		if i+1 < len(lane) {
			beforeID = lane[i+1].ID
		}
		if i > 0 {
			afterID = lane[i-1].ID
		}
		return beforeID, afterID
	}
	return "", ""
}

// Lanes returns the lane vocabulary in board order.
func (b *Board) Lanes() []Lane { return b.lanes }

// Lane resolves a lane by its slug, nil when unknown.
func (b *Board) Lane(name string) *Lane {
	for i := range b.lanes {
		if b.lanes[i].Name == name {
			return &b.lanes[i]
		}
	}
	return nil
}

// LaneIndex is the lane's position in board order, or -1.
func (b *Board) LaneIndex(name string) int {
	for i, l := range b.lanes {
		if l.Name == name {
			return i
		}
	}
	return -1
}

// Tasks returns every task on the board, unordered.
func (b *Board) Tasks() []*Task { return b.tasks }

// Unlaned is every task whose Status names no lane. Lanes come verbatim from
// furrow's config, so a lane renamed or removed while shards still carry it
// leaves such tasks off every lane-driven surface (column, table row, band)
// while Tasks() still counts them; the roadmap and the dep graph read Tasks()
// and do draw them. A total reported against Tasks() has to name this gap or
// count the lanes instead, or it is a lie about what is on screen.
func (b *Board) Unlaned() []*Task {
	var out []*Task
	for _, t := range b.tasks {
		if b.Lane(t.Status) == nil {
			out = append(out, t)
		}
	}
	return out
}

// checkTarget resolves an id AND a checklist index — the pair the three
// checklist writes guard before touching anything. The nil-task arm must come
// first: the bounds test dereferences the task it just refused to find.
func (b *Board) checkTarget(id string, i int) (*Task, error) {
	t, err := b.mustTask(id)
	if err != nil {
		return nil, err
	}
	if i < 0 || i >= len(t.Checklist) {
		return nil, fmt.Errorf("task %s has no checklist item %d", id, i)
	}
	return t, nil
}

// mustTask resolves an id to the task it names, or the one refusal every write
// answers an unknown id with. Eleven methods open this way, and a second
// wording for the same mistake would reach the status line as two different
// messages for it. memstore repeats the string for its own reads; that copy is
// across a package boundary and stays.
func (b *Board) mustTask(id string) (*Task, error) {
	t := b.Task(id)
	if t == nil {
		return nil, fmt.Errorf("unknown task %q", id)
	}
	return t, nil
}

// Task looks a task up by id, nil when absent.
func (b *Board) Task(id string) *Task {
	for _, t := range b.tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// LaneTasks returns a lane's tasks ordered by priority (id breaks ties, so the
// order is total and stable).
func (b *Board) LaneTasks(lane string) []*Task {
	var out []*Task
	for _, t := range b.tasks {
		if t.Status == lane {
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// IndexIn is the task's position within its lane, or -1.
func (b *Board) IndexIn(lane, id string) int {
	for i, t := range b.LaneTasks(lane) {
		if t.ID == id {
			return i
		}
	}
	return -1
}

// AdjustDropIndex converts an insertion index measured against a lane AS
// DISPLAYED — which still contains the moving card, because neither move mode
// nor a mouse drag reflows the board under the cursor — into the post-removal
// index MoveTo expects.
//
// This is the remove-then-insert boundary. Without it, dragging a card one slot
// DOWN inside its own lane is a no-op (the vacated slot absorbs the move), the
// classic off-by-one in every hand-rolled kanban.
func AdjustDropIndex(sameLane bool, fromIdx, idx int) int {
	if sameLane && idx > fromIdx {
		return idx - 1
	}
	return idx
}

// MoveTo places task id into lane at insertion index idx, where idx counts the
// destination lane WITHOUT the task (see AdjustDropIndex). It edits the sparse
// Priority field; only when the gap between neighbours is exhausted does it
// respace the whole lane, returning the ids it renumbered — furrow's contract.
func (b *Board) MoveTo(id, lane string, idx int) (renumbered []string, err error) {
	t, err := b.mustTask(id)
	if err != nil {
		return nil, err
	}
	dst := b.Lane(lane)
	if dst == nil {
		return nil, fmt.Errorf("unknown lane %q", lane)
	}

	var peers []*Task
	for _, x := range b.LaneTasks(lane) {
		if x.ID != id {
			peers = append(peers, x)
		}
	}
	if idx < 0 {
		idx = 0
	}
	if idx > len(peers) {
		idx = len(peers)
	}

	b.enterLane(t, dst)

	if p, ok := sparsePriority(peers, idx); ok {
		t.Priority = p
		return nil, nil
	}
	return b.respace(lane, t, idx), nil
}

// sparsePriority finds a priority strictly between the neighbours at the
// insertion point, reporting false when the gap is exhausted.
func sparsePriority(peers []*Task, idx int) (int, bool) {
	switch {
	case len(peers) == 0:
		return priorityStep, true
	case idx == 0:
		if hi := peers[0].Priority; hi > priorityStep {
			return hi - priorityStep, true
		}
		return 0, false
	case idx == len(peers):
		return peers[len(peers)-1].Priority + priorityStep, true
	default:
		lo, hi := peers[idx-1].Priority, peers[idx].Priority
		if hi-lo >= 2 {
			return lo + (hi-lo)/2, true
		}
		return 0, false
	}
}

// respace rewrites the whole lane on the 10-step grid with t inserted at idx,
// returning the OTHER ids whose priority moved. Their Updated deliberately does
// not advance: a respace is positional bookkeeping, not progress.
func (b *Board) respace(lane string, t *Task, idx int) []string {
	var order []*Task
	for _, x := range b.LaneTasks(lane) {
		if x.ID != t.ID {
			order = append(order, x)
		}
	}
	if idx > len(order) {
		idx = len(order)
	}
	order = append(order[:idx:idx], append([]*Task{t}, order[idx:]...)...)

	var moved []string
	for i, x := range order {
		p := (i + 1) * priorityStep
		if x.Priority != p {
			if x.ID != t.ID {
				moved = append(moved, x.ID)
			}
			x.Priority = p
		}
	}
	return moved
}

func (b *Board) isDoneLane(name string) bool {
	l := b.Lane(name)
	return l != nil && l.Done
}

// DoneLane names the done lane, "" when the board has none.
func (b *Board) DoneLane() string {
	for _, l := range b.lanes {
		if l.Done {
			return l.Name
		}
	}
	return ""
}

// IsTerminal reports whether status names a terminal lane (Lane.Terminal). A
// status naming no lane is NOT terminal — furrow answers the same way, its
// IsTerminal being a lookup in the configured set — so an unlaned member
// counts as open below, exactly as `furrow epic done` would disclose it.
func (b *Board) IsTerminal(status string) bool {
	l := b.Lane(status)
	return l != nil && l.Terminal
}

// OpenMembers is the box's members still in a non-terminal lane, unordered
// like Tasks(): the set `furrow epic done --json` discloses as open_members
// after the write and `furrow lint` warns epic-closed for, read here BEFORE
// the close so the gate can count it. Total − Done is not this number: a
// member parked in a terminal lane other than done is neither (t-321c).
func (b *Board) OpenMembers(epicID string) []*Task {
	var out []*Task
	for _, t := range b.tasks {
		if t.Epic == epicID && !b.IsTerminal(t.Status) {
			out = append(out, t)
		}
	}
	return out
}

// ParkedMembers is the box's members in a terminal lane other than done —
// settled by furrow's count and not open by OpenMembers, so a gate can name
// them instead of showing a number that does not add up.
func (b *Board) ParkedMembers(epicID string) []*Task {
	var out []*Task
	for _, t := range b.tasks {
		if t.Epic == epicID && b.IsTerminal(t.Status) && !b.isDoneLane(t.Status) {
			out = append(out, t)
		}
	}
	return out
}

// enterLane switches t into dst and stamps what the switch means. Priority
// is the caller's: MoveTo places the task, Close leaves it where it was.
func (b *Board) enterLane(t *Task, dst *Lane) {
	wasDone := b.isDoneLane(t.Status)
	t.Status = dst.Name
	t.Updated = nowFn().UTC().Truncate(time.Second)
	switch {
	case dst.Done && !wasDone:
		t.Closed = t.Updated
		// furrow CONSUMES the rule on a close — the successor carries it, and a
		// reopen does not hand it back — so the optimistic card must stop
		// saying "repeats" now rather than at the re-read.
		t.Repeat, t.RepeatAnchor = "", time.Time{}
	case !dst.Done && wasDone:
		t.Closed = time.Time{}
	}
}

// Close moves a task to the done lane and KEEPS its priority: `furrow done`
// changes the lane and the stamps and nothing else (measured on v10: a ready
// task at 120 sits in done at 120), so an optimistic append at the lane's
// end put the card at the bottom of Done and the re-read that follows the
// write moved it up among the earlier closes (t-s5tj).
func (b *Board) Close(id string) error {
	d := b.DoneLane()
	if d == "" {
		return fmt.Errorf("board has no done lane")
	}
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	if t.Status == d {
		return nil
	}
	b.enterLane(t, b.Lane(d))
	return nil
}

// ToggleCheck flips checklist item i and stamps Updated.
func (b *Board) ToggleCheck(id string, i int) error {
	t, err := b.checkTarget(id, i)
	if err != nil {
		return err
	}
	t.Checklist[i].Done = !t.Checklist[i].Done
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// SetBody replaces a task's prose and stamps Updated — the optimistic half of
// Provider.PersistBody. An empty replacement, whitespace-only included, is
// `furrow edit --body`'s refusal (exit 2, "a body is never cleared this way";
// measured on v5.0.0, which trims before judging), so the same gesture is
// unreachable here and a wiped $EDITOR buffer keeps the old body instead of
// landing optimistically and getting yanked by the rollback.
func (b *Board) SetBody(id, body string) error {
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("%s: replacement body is empty — a body is never cleared", id)
	}
	t.Body = body
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// dueOffset is furrow's signed-offset form: a sign, a count, and a
// minute/hour/day/week unit. Either sign is legal (`-1d` back-dates); a zero
// count has the shape but is refused (ParseDue).
var dueOffset = regexp.MustCompile(`^[+-][0-9]+[mhdw]$`)

// ParseDue mirrors furrow's `--due` grammar so the TUI can validate a keystroke
// without a round trip: a bare day (which furrow reads as the WHOLE day, i.e.
// its end in the board's calendar — Zone), a day+time read in that calendar,
// an RFC3339 instant, or a signed offset from now. The grammar itself stays
// furrow's — ridge sends the raw string on to `furrow set --due` and this
// value only has to hold until the post-persist reconcile re-reads furrow's
// own truth. Keep it a mirror: a form this refuses is a form the UI cannot
// reach at all. Exported for the add paths (AddOptions.Validate, memstore's
// fixture add) — same mirror, one spelling.
func ParseDue(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if dueOffset.MatchString(s) {
		n, err := strconv.Atoi(s[:len(s)-1]) // Atoi keeps the sign
		if err == nil && n == 0 {
			// furrow's refusal, word for word (internal/app/due.go).
			return time.Time{}, fmt.Errorf("due %q is a zero offset, which promises this very second; "+
				"spell today as its date (%s) or push it ahead (+1d)", s, nowFn().In(Zone()).Format("2006-01-02"))
		}
		if err == nil {
			unit := map[byte]time.Duration{
				'm': time.Minute,
				'h': time.Hour,
				'd': 24 * time.Hour,
				'w': 7 * 24 * time.Hour,
			}[s[len(s)-1]]
			// A Duration is int64 nanoseconds, so ~292 years' worth of any
			// unit wraps and lands in the PAST: `+999999d` became 1841, i.e.
			// a promise for the far future stored as overdue. furrow's own
			// parseRelativeOffset carries this guard (internal/app/
			// query_date.go) — mirror it, falling through to the absolute
			// parsers so the form surfaces as the ordinary refusal below.
			if int64(n) <= math.MaxInt64/int64(unit) && int64(n) >= math.MinInt64/int64(unit) {
				return nowFn().UTC().Add(time.Duration(n) * unit).Truncate(time.Second), nil
			}
		}
	}
	// A bare day is a promise for the whole day, so it lands at its last
	// second in the board's calendar — not at midnight, which would flag the
	// task overdue all day. Built as a WALL-CLOCK 23:59:59 from the typed
	// y/m/d, as furrow's ParseDue builds it (internal/app/due.go): midnight +
	// 24h − 1s lands an hour off on a DST day, and a ParseInLocation of a day
	// whose midnight does not exist (Santiago springs forward AT 00:00)
	// normalizes to the day before.
	if u, err := time.Parse("2006-01-02", s); err == nil {
		return time.Date(u.Year(), u.Month(), u.Day(), 23, 59, 59, 0, Zone()).UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	// The zoneless wall-clock spellings, in furrow's own list and order
	// (internal/app/due.go dueLayouts). The mirror was two layouts short for
	// a month: "2026-09-13 10:30" typed into the edit overlay was refused
	// here and accepted by `furrow set --due`.
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, Zone()); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("due %q is not a date: use YYYY-MM-DD (the whole day), "+
		"YYYY-MM-DDTHH:MM[:SS] (a space works too), an RFC3339 instant, or a signed offset like +1d/+2h", s)
}

// DueSpelling is ParseDue's inverse: the spelling that reads back to the
// same instant, for an input that opens on a stored due. A whole-day due
// (the last second of its day in the board's calendar) is its day, since
// that is what a bare day binds; any other instant carries its wall clock,
// the seconds only when they are not zero. A wall clock that does not read
// back (the repeated hour of a DST fall-back) is spelled as an RFC3339
// instant in the zone instead, and one that still does not (a zone offset
// carrying seconds, which RFC3339 cannot spell) as the UTC instant, which
// always does. Zero is "": no promise, an empty input.
func DueSpelling(due time.Time) string {
	if due.IsZero() {
		return ""
	}
	wall := due.In(Zone())
	var s string
	switch {
	case wall.Hour() == 23 && wall.Minute() == 59 && wall.Second() == 59:
		s = wall.Format("2006-01-02")
	case wall.Second() == 0:
		s = wall.Format("2006-01-02T15:04")
	default:
		s = wall.Format("2006-01-02T15:04:05")
	}
	if readsBack(s, due) {
		return s
	}
	if s = wall.Format(time.RFC3339Nano); readsBack(s, due) {
		return s
	}
	return due.UTC().Format(time.RFC3339Nano)
}

func readsBack(s string, due time.Time) bool {
	back, err := ParseDue(s)
	return err == nil && back.Equal(due)
}

// validateRef mirrors the one refusal furrow's ref flags still have: an empty
// --add-ref is furrow's own exit 2. Everything else is free text that reaches
// the store verbatim — `,` and `"` included — since furrow #317 made the ref
// flags (`set --add-ref` / `--rm-ref` in v11, and `add --ref`) pflag
// StringArrays (measured on dev 82b181b). Do not reintroduce a character
// filter here: it would refuse refs furrow accepts.
func validateRef(r string) error {
	if r == "" {
		return fmt.Errorf("a ref cannot be empty")
	}
	return nil
}

// SetFields applies a metadata patch locally and stamps Updated — the
// optimistic half of Provider.PersistFields. It validates BEFORE mutating,
// so a refused gesture leaves the task untouched.
func (b *Board) SetFields(id string, p FieldPatch) error {
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	for _, v := range []*int{p.Value, p.Effort} {
		if v != nil && (*v < 0 || *v > 5) {
			return fmt.Errorf("estimate %d: want 1..5, or 0 to clear", *v)
		}
	}
	if p.Title != nil && strings.TrimSpace(*p.Title) == "" {
		return fmt.Errorf("a title cannot be empty")
	}
	for _, r := range p.AddRefs {
		if err := validateRef(r); err != nil {
			return err
		}
	}
	var due time.Time
	if p.Due != nil && *p.Due != "" {
		d, err := ParseDue(*p.Due)
		if err != nil {
			return err
		}
		due = d
	}
	// furrow's refusals around a rule, in its order (measured on v6.0.0, and
	// the start half on a v12 build, 6bf0604): a blank rule; a rule with
	// neither a due nor a start to count from, and a repeating task keeping
	// that date until the rule is dropped — `--clear-due --clear-repeat` in
	// one write is accepted, so the coupling reads the state AFTER the patch,
	// and only when the patch touches either side (a task already carrying a
	// rule with no date, which no furrow write produces, must still take a
	// label); a due given to a series of start dates, or taken from a series
	// that has a start too, which would change the date the series counts
	// from and needs the rule in the same write; then a rule on a closed
	// task, which could never fire — `--clear-repeat` there is exit 0. The
	// spelling itself is not judged: the grammar has one home.
	dueAfter, repeatAfter := t.Due, t.Repeat
	if p.Due != nil {
		dueAfter = due
	}
	if p.Repeat != nil {
		if *p.Repeat != "" && strings.TrimSpace(*p.Repeat) == "" {
			return fmt.Errorf("repeat: needs a rule — an empty input drops it")
		}
		repeatAfter = strings.TrimSpace(*p.Repeat)
	}
	if (p.Due != nil || p.Repeat != nil) && repeatAfter != "" && dueAfter.IsZero() && t.Start.IsZero() {
		if p.Repeat != nil {
			return fmt.Errorf("%s has no due and no start — a rule counts from the first occurrence, so set the due first", id)
		}
		return fmt.Errorf("%s repeats, so it must keep a due — drop the rule first", id)
	}
	if p.Due != nil && p.Repeat == nil && t.Repeat != "" && t.Due.IsZero() != dueAfter.IsZero() {
		if dueAfter.IsZero() {
			return fmt.Errorf("%s repeats on its due — drop the rule first, or the series would count from its start", id)
		}
		return fmt.Errorf("%s repeats on its start — drop the rule first, or the series would count from the due", id)
	}
	if p.Due != nil && !dueAfter.IsZero() && t.Start.After(dueAfter) {
		return fmt.Errorf("%s starts %s, after that due", id, t.Start.In(Zone()).Format("2006-01-02"))
	}
	if p.Repeat != nil && repeatAfter != "" && !t.Closed.IsZero() {
		return fmt.Errorf("%s is closed, so a rule on it could never fire — reopen it first, or drop the rule", id)
	}

	if p.Value != nil {
		t.Value = *p.Value
	}
	if p.Effort != nil {
		t.Effort = *p.Effort
	}
	for _, l := range p.AddLabels {
		if l != "" && !slices.Contains(t.Labels, l) {
			t.Labels = append(t.Labels, l)
		}
	}
	for _, l := range p.RmLabels {
		t.Labels = slices.DeleteFunc(t.Labels, func(s string) bool { return s == l })
	}
	if p.Epic != nil {
		t.Epic = *p.Epic
	}
	if p.Due != nil {
		t.Due = due
	}
	if p.Repeat != nil {
		// Every rule write anchors the series at the task's due as of the
		// same write — `--due X --repeat R` at X, `--repeat R` alone at the
		// due already carried, a re-commit of the same rule included — or at
		// its start when it has no due; a due write alone moves THIS
		// occurrence and never the anchor.
		t.Repeat, t.RepeatAnchor = repeatAfter, time.Time{}
		if repeatAfter != "" {
			t.RepeatAnchor = t.Due
			if t.Due.IsZero() {
				t.RepeatAnchor = t.Start
			}
		}
	}
	if p.Title != nil {
		t.Title = strings.TrimSpace(*p.Title)
	}
	for _, r := range p.AddRepos {
		if r != "" && !slices.Contains(t.Repos, r) {
			t.Repos = append(t.Repos, r)
		}
	}
	for _, r := range p.RmRepos {
		t.Repos = slices.DeleteFunc(t.Repos, func(s string) bool { return s == r })
	}
	// Append order preserved, add idempotent, rm exact-match — the contract
	// of `furrow set --add-ref` / `--rm-ref` (refs are a sequence, not a
	// sorted set). Nothing here narrows: the only refusal is the empty add,
	// already made above.
	for _, r := range p.AddRefs {
		if !slices.Contains(t.Refs, r) {
			t.Refs = append(t.Refs, r)
		}
	}
	for _, r := range p.RmRefs {
		t.Refs = slices.DeleteFunc(t.Refs, func(s string) bool { return s == r })
	}
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// AppendNote adds text as a new paragraph at the end of the body and stamps
// Updated — the optimistic half of Provider.PersistNote. It mirrors `furrow
// note` (v4.0.0 appendBody/normalizeNote, re-measured on dev 60074b8): the
// text loses its own trailing newlines, an empty body becomes the text alone,
// and any other body is padded up to AT LEAST one blank line before the text —
// existing trailing newlines are kept, never collapsed ("body\n\n\n" + note is
// "body\n\n\nnote\n"). An empty or whitespace-only text is furrow's "note text
// is empty" refusal (exit 2), so the same gesture is unreachable here.
func (b *Board) AppendNote(id, text string) error {
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	body, err := appendParagraph(t.Body, text)
	if err != nil {
		return err
	}
	t.Body = body
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// appendParagraph is `furrow note`'s composition over any body — a task's or
// a box's — with its two refusals.
func appendParagraph(body, text string) (string, error) {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("note text is empty")
	}
	if text == "-" {
		// furrow's readTextArg reads `-` as "take the note from stdin" — a
		// convention `--` does not stop, and ridge execs furrow with stdin on
		// /dev/null, so the write would land as exit 2 AFTER the optimistic
		// apply showed the paragraph (measured on v4.0.0 cmd_mutate.go).
		return "", fmt.Errorf("a note of just %q is furrow's read-from-stdin marker", text)
	}
	var s strings.Builder
	s.WriteString(body)
	if body != "" {
		if !strings.HasSuffix(body, "\n") {
			s.WriteString("\n")
		}
		if !strings.HasSuffix(body, "\n\n") {
			s.WriteString("\n")
		}
	}
	s.WriteString(text)
	s.WriteString("\n")
	return s.String(), nil
}

// mustEpic resolves a box or names the miss, for the three writes below.
func (b *Board) mustEpic(id string) (*EpicInfo, error) {
	e := b.Epic(id)
	if e == nil {
		return nil, fmt.Errorf("unknown epic %q", id)
	}
	return e, nil
}

// SetEpicBody is SetBody on a box — the optimistic half of Provider.PersistBody
// with a box id (furrow's edit takes either entity), the same refusal of an
// empty replacement. It writes the indexed entity and re-indexes, because
// Epics() is a COPY (indexEpics) that would otherwise keep the old prose.
func (b *Board) SetEpicBody(id, body string) error {
	e, err := b.mustEpic(id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("%s: replacement body is empty — a body is never cleared", id)
	}
	e.Body = body
	e.Updated = nowFn().UTC().Truncate(time.Second)
	b.indexEpics()
	return nil
}

// AppendEpicNote is AppendNote on a box (Provider.PersistNote's optimistic half
// with a box id).
func (b *Board) AppendEpicNote(id, text string) error {
	e, err := b.mustEpic(id)
	if err != nil {
		return err
	}
	body, err := appendParagraph(e.Body, text)
	if err != nil {
		return err
	}
	e.Body = body
	e.Updated = nowFn().UTC().Truncate(time.Second)
	b.indexEpics()
	return nil
}

// DepAdd makes id wait on dep and stamps Updated — the optimistic half of
// Provider.PersistDepAdd. It mirrors `furrow set --add-dep`'s contract the way ParseDue
// mirrors --due: every dep must exist, adding is acyclic and idempotent. Keep
// it a mirror — a form this refuses is a form the UI cannot reach at all, and
// the acyclic walk here only has to hold until the persist's own verdict.
func (b *Board) DepAdd(id, dep string) error {
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	if b.Task(dep) == nil {
		return fmt.Errorf("unknown dep %q — every dep must exist", dep)
	}
	if dep == id {
		return fmt.Errorf("%s cannot depend on itself", id)
	}
	if slices.Contains(t.Deps, dep) {
		return nil // idempotent, like furrow's own add
	}
	if b.depReaches(dep, id, map[string]bool{}) {
		return fmt.Errorf("%s → %s would close a cycle — deps are acyclic", id, dep)
	}
	t.Deps = append(t.Deps, dep)
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// depReaches reports whether goal is reachable from id along dep edges.
func (b *Board) depReaches(id, goal string, seen map[string]bool) bool {
	if id == goal {
		return true
	}
	if seen[id] {
		return false
	}
	seen[id] = true
	t := b.Task(id)
	if t == nil {
		return false
	}
	for _, d := range t.Deps {
		if b.depReaches(d, goal, seen) {
			return true
		}
	}
	return false
}

// DepRm removes id's dependency on dep and stamps Updated.
func (b *Board) DepRm(id, dep string) error {
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	if !slices.Contains(t.Deps, dep) {
		return fmt.Errorf("%s does not depend on %q", id, dep)
	}
	t.Deps = slices.DeleteFunc(t.Deps, func(s string) bool { return s == dep })
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// CheckAdd appends a checklist item and stamps Updated.
func (b *Board) CheckAdd(id, text string) error {
	t, err := b.mustTask(id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("a checklist item cannot be empty")
	}
	t.Checklist = append(t.Checklist, ChecklistItem{Text: text})
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// CheckRm deletes checklist item i and stamps Updated.
func (b *Board) CheckRm(id string, i int) error {
	t, err := b.checkTarget(id, i)
	if err != nil {
		return err
	}
	t.Checklist = append(t.Checklist[:i], t.Checklist[i+1:]...)
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// CheckReword replaces checklist item i's text and stamps Updated.
func (b *Board) CheckReword(id string, i int, text string) error {
	t, err := b.checkTarget(id, i)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("a checklist item cannot be empty")
	}
	t.Checklist[i].Text = text
	t.Updated = nowFn().UTC().Truncate(time.Second)
	return nil
}

// Append adds an externally-created task to the snapshot (the mock store's
// add; the real store re-reads instead).
func (b *Board) Append(t *Task) { b.tasks = append(b.tasks, t) }
