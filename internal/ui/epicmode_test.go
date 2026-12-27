package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	lg "charm.land/lipgloss/v2"

	"github.com/akira-toriyama/ridge/internal/board"
	"github.com/akira-toriyama/ridge/internal/store/memstore"
)

// epicDepsListOnLastRow parks the epic overlay in e-one's deps list with two
// edges seeded and the cursor on the LAST of them.
//
// The row it points at is the one every caller's removal takes away, so a
// version of this that opened on row 0 would leave all three tests exercising
// nothing. listIdx is set AFTER openEpicField, which re-zeroes it.
//
// e-three is deliberately unresolvable: scriptedEpicBoard has no such box, and
// the deps arm of epicListRows hands back the raw ids without resolving them.
func epicDepsListOnLastRow(t *testing.T) *Model {
	t.Helper()
	m, _ := storeFirstModel(t)
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	m.b.Epic("e-one").Deps = []string{"e-two", "e-three"}
	m.epic.menuIdx = int(epicFieldDeps)
	if c := m.openEpicField(epicFieldDeps, m.b.Epic(m.epic.id)); c != nil {
		_ = c
	}
	m.epic.listIdx = 1
	return m
}

// chooseLane opens the overlay's lane list and presses ⏎ on one lane: the
// overlay is left on the reason input, or on the close gate with the re-read a
// live store needs as the returned Cmd.
func chooseLane(t *testing.T, m *Model, name string) tea.Cmd {
	t.Helper()
	m.epic.stage, m.epic.menuIdx = stageMenu, int(epicFieldLane)
	press(m, "enter")
	for i, l := range m.b.EpicLanes() {
		if l.Name == name {
			m.epic.listIdx = i
			_, c := m.Update(keyMsg("enter"))
			return c
		}
	}
	t.Fatalf("the board has no epic lane %q", name)
	return nil
}

// closeThrough drives a close to its provider call: the gate opens on a re-read
// (openCloseGate) and refuses ⏎ until it lands, so land it, then confirm.
func closeThrough(t *testing.T, m *Model, lane string) tea.Cmd {
	t.Helper()
	if read := chooseLane(t, m, lane); read != nil {
		m.Update(read())
	}
	return m.onEpicKey(keyMsg("enter"))
}

// sliceOnEpicAxis opens the panel, puts it on the epic axis and lands the cursor
// on a box — the state every epic gesture starts from.
func sliceOnEpicAxis(t *testing.T, m *Model, id string) {
	t.Helper()
	m.toggleSlice()
	m.sliceField = sliceEpic
	for i, r := range m.sliceRows() {
		if r.value == id {
			m.sliceIdx = i
			return
		}
	}
	t.Fatalf("%s is not a row on the epic axis", id)
}

// Neither epic key may be a SILENT no-op on the axes where it cannot act:
// onSliceKey has no default case, so an axis-conditional binding would be a
// dead key — the failure ^d/^u was fixed for (t-84r1).
func TestEpicKeysExplainThemselvesOnTheOtherAxes(t *testing.T) {
	for _, axis := range []struct {
		name  string
		field sliceField
	}{{"repo", sliceRepo}, {"label", sliceLabel}} {
		for _, k := range []string{"m", "A", "z"} {
			m := boardModel(t, 240, 50)
			m.toggleSlice()
			m.sliceField = axis.field
			m.status, m.statusErr = "", false
			press(m, k)
			if m.mode == modeEpic {
				t.Errorf("%s on the %s axis opened the epic overlay", k, axis.name)
			}
			if m.sliceEpicAll {
				t.Errorf("%s on the %s axis widened the epic axis anyway", k, axis.name)
			}
			if m.status == "" {
				t.Errorf("%s on the %s axis did nothing and said nothing", k, axis.name)
			}
			if !strings.Contains(m.status, "epic axis") {
				t.Errorf("%s on the %s axis said %q — it must name the axis that answers it",
					k, axis.name, m.status)
			}
		}
	}
}

// A box closed in an earlier session is reachable ONLY through the widened
// axis: the default population hides it, and `m` is the only door to the
// overlay that owns the way back. Without this it ships unreachable.
func TestTheWidenedEpicAxisIsWhatReachesAClosedBox(t *testing.T) {
	m := boardModel(t, 240, 50)
	m.toggleSlice()
	m.sliceField = sliceEpic

	has := func() bool {
		for _, r := range m.sliceRows() {
			if r.value == "e-2b7h" {
				return true
			}
		}
		return false
	}
	if has() {
		t.Fatal("the default epic axis must not list a closed box")
	}
	press(m, "z")
	if !m.sliceEpicAll || !has() {
		t.Fatal("z must widen the epic axis to the closed boxes")
	}
	// The row has to SAY it is closed, or the widened list is 153 rows of
	// which the user cannot tell which are finished.
	var row string
	for _, r := range m.sliceRows() {
		if r.value == "e-2b7h" {
			row = r.lines[0]
		}
	}
	// HasPrefix, not Contains: the marker has to LEAD the row. Riding the
	// suffix it sat after the title's ellipsis — present in the string, and
	// the last thing on the row a reader scanning the column would find.
	if !strings.HasPrefix(row, glyphDone+" ") {
		t.Errorf("closed row = %q, want it to lead with the closed marker %q", row, glyphDone)
	}
	// And back: it is a toggle, not a one-way widening.
	press(m, "z")
	if m.sliceEpicAll || has() {
		t.Error("z must narrow the axis again")
	}
}

// The panel's note is the ONLY place m/A can be advertised: the panel is modal,
// so `?` cannot be typed inside it and HelpSections omits the modals. Written
// once at open, the note went stale on the first tab.
func TestSliceNoteAdvertisesTheEpicKeysOnlyOnTheEpicAxis(t *testing.T) {
	m := boardModel(t, 240, 50)
	m.toggleSlice() // opens on the repo axis
	if strings.Contains(m.status, "new box") {
		t.Errorf("the repo axis advertises a box key: %q", m.status)
	}
	for m.sliceField != sliceEpic {
		m.cycleSliceField(+1)
	}
	if !strings.Contains(m.status, "manages the box") || !strings.Contains(m.status, "new box") {
		t.Errorf("the epic axis note does not advertise m/A: %q", m.status)
	}
	m.cycleSliceField(+1)
	if strings.Contains(m.status, "manages the box") {
		t.Errorf("the note survived the axis switch: %q", m.status)
	}
}

// The overlay holds the box's ID, not the panel row index: furrow orders
// `epic ls` by lane, so the very write the overlay issues can move the row.
func TestEpicOverlayHoldsTheIDAcrossAReorderedPanel(t *testing.T) {
	m := boardModel(t, 240, 50)
	sliceOnEpicAxis(t, m, "e-c4mt")
	press(m, "m")
	if m.mode != modeEpic || m.epic == nil {
		t.Fatalf("m did not open the overlay (mode=%v)", m.mode)
	}
	if m.epic.id != "e-c4mt" {
		t.Fatalf("the overlay opened on %q, want e-c4mt", m.epic.id)
	}

	// Simulate the row moving: the cursor now points somewhere else entirely.
	m.sliceIdx = 0
	if got := m.epicBox(); got == nil || got.ID != "e-c4mt" {
		t.Errorf("the overlay followed the cursor instead of holding its id: %+v", got)
	}
}

// esc from the menu returns to the PANEL, which is still open and still where
// the cursor is. modeNormal would leave it rendered but unfocused.
func TestEpicOverlayEscReturnsToTheSlicePanel(t *testing.T) {
	m := boardModel(t, 240, 50)
	sliceOnEpicAxis(t, m, "e-c4mt")
	press(m, "m", "esc")
	if m.epic != nil {
		t.Error("esc left the overlay state behind")
	}
	if m.mode != modeSlice {
		t.Errorf("esc landed in mode %v, want modeSlice — the panel is still open", m.mode)
	}
	// The status row must describe the PANEL again. The overlay's own note says
	// "⏎ pick a field", which in the panel is false — there ⏎ slices — and it is
	// also the only place the panel's m/A keys are advertised.
	if strings.Contains(m.status, "pick a field") || !strings.Contains(m.status, "slice by epic") {
		t.Errorf("status = %q — esc left the overlay's note over the panel", m.status)
	}
}

// The lane list says what each lane does to a box, since the names are the
// board's own, and states the active lane's precondition BEFORE the keystroke:
// furrow refuses a box past the repo's limit rather than swapping one out, so a
// list that only named the lane would make exit 2 the first news of the rule.
func TestTheLaneListSaysWhatEachLaneIsAndWhichIsFull(t *testing.T) {
	rows := func(id string) string {
		m := boxOverlay(t, id)
		m.epic.menuIdx = int(epicFieldLane)
		press(m, "enter")
		return frame(m)
	}
	// e-c4mt's repo has its two active boxes already.
	out := rows("e-c4mt")
	for _, want := range []string{
		"  " + glyphEpicActive + " active — kyushu-trip is at its limit of 2 active (e-9wtv, e-fw2m)",
		"● " + glyphEpicNamed + " shortlist ", // no role, so no description
		"    someday — where a new box goes",
		"    standing — permanent: never asked to finish",
		"  " + glyphDone + " achieved — closes it as finished",
		"  " + glyphDone + " dropped — closes it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the lane list lost %q:\n%s", want, out)
		}
	}
	// e-p3dx's repo has none, so the lane reads as its role.
	if out := rows("e-p3dx"); !strings.Contains(out, glyphEpicActive+" active — open for work") || strings.Contains(out, "at its limit") {
		t.Errorf("a box with a free slot must read the active lane's role:\n%s", out)
	}
}

// ⏎ on the lane the box is in moves nothing, and that is where the list opens:
// two ⏎ in a row on the menu's lane row must not write.
func TestTheLaneListOpensOnTheBoxesOwnLaneAndMovesNothingThere(t *testing.T) {
	m := boxOverlay(t, "e-p3dx")
	m.epic.menuIdx = int(epicFieldLane)
	press(m, "enter")
	if got := m.b.EpicLanes()[m.epic.listIdx].Name; got != "standing" {
		t.Errorf("the list opened on %q, want the box's own lane", got)
	}
	press(m, "enter")
	if m.epic.stage != stageMenu || len(m.pending) != 0 || m.inflight || m.statusErr {
		t.Errorf("stage %d, pending %d, status %q — want the menu and no write", m.epic.stage, len(m.pending), m.status)
	}
}

// What furrow answers about the box to return to is shown for a box that held
// a slot, and for no other: it answers for any box that closes.
func TestThePreviousBoxIsNamedOnlyWhenASlotWasGivenUp(t *testing.T) {
	for _, tc := range []struct{ box, want string }{
		{"e-two", "epic move e-two someday · previous: e-prev 前の箱"}, // active
		{"e-one", "epic move e-one standing"},
	} {
		m, p := storeFirstModel(t)
		p.epicPrev = board.EpicPrevious{ID: "e-prev", Title: "前の箱"}
		sliceOnEpicAxis(t, m, tc.box)
		press(m, "m")
		chooseLane(t, m, strings.Fields(tc.want)[3])
		cmd := m.onEpicKey(keyMsg("enter"))
		if cmd == nil {
			t.Fatalf("%s: the move queued no write", tc.box)
		}
		m.onPersistDone(cmd().(persistDoneMsg))
		if m.status != tc.want {
			t.Errorf("status = %q, want %q", m.status, tc.want)
		}
	}
}

// The list sub-editor: which way each row toggles, and the meta key=value parse.
// All four fields were reachable with zero coverage.
func TestEpicListSubEditorTogglesAndParses(t *testing.T) {
	newOverlay := func(t *testing.T, f epicField) (*Model, *scriptedProvider) {
		t.Helper()
		p := newScriptedProvider(scriptedEpicBoard)
		m := New(p, Options{})
		m.w, m.h = 240, 50
		m.recompute()
		sliceOnEpicAxis(t, m, "e-one")
		press(m, "m")
		m.epic.menuIdx = int(f)
		if c := m.openEpicField(f, m.b.Epic(m.epic.id)); c != nil {
			_ = c
		}
		return m, p
	}

	// A label the box does NOT carry toggles ON; one it carries toggles OFF.
	t.Run("labels", func(t *testing.T) {
		m, p := newOverlay(t, epicFieldLabels)
		// The vocabulary is the union of the labels on the board's tasks,
		// and the scripted board carries none: label its one task so the
		// list has a row to toggle. (This subtest skipped on every run.)
		m.b.Task("t-a").Labels = []string{"lab"}
		rows := m.epicListRows(m.b.Epic("e-one"))
		if len(rows) == 0 {
			t.Fatal("setup: a labelled task left the vocabulary empty")
		}
		m.epic.listIdx = 0
		cmd := m.epicListSelect(m.b.Epic("e-one"), rows)
		if cmd == nil {
			t.Fatal("selecting a label queued no write")
		}
		cmd()
		if len(p.calls) != 1 || !strings.HasPrefix(p.calls[0], "epicset ") {
			t.Errorf("calls = %v, want one epicset", p.calls)
		}
		// The call string names only the box; the direction is in the patch.
		// Asserting the call alone stayed green with Add and Rm swapped.
		if got := p.epicPatch; len(got.AddLabels) != 1 || got.AddLabels[0] != "lab" || len(got.RmLabels) != 0 {
			t.Errorf("a label the box lacks patched %+v, want AddLabels=[lab]", got)
		}
		// The OFF direction on a fresh overlay: the first write is still
		// pending in this one and storeFirstWrite refuses a second. The
		// scripted provider records rather than applies, so seed the label
		// on the box the overlay reads.
		m, p = newOverlay(t, epicFieldLabels)
		m.b.Task("t-a").Labels = []string{"lab"}
		m.b.Epic("e-one").Labels = []string{"lab"}
		rows = m.epicListRows(m.b.Epic("e-one"))
		m.epic.listIdx = 0
		cmd = m.epicListSelect(m.b.Epic("e-one"), rows)
		if cmd == nil {
			t.Fatal("selecting a carried label queued no write")
		}
		cmd()
		if got := p.epicPatch; len(got.RmLabels) != 1 || got.RmLabels[0] != "lab" || len(got.AddLabels) != 0 {
			t.Errorf("a label the box carries patched %+v, want RmLabels=[lab]", got)
		}
	})

	// A dep row points ONE way: selecting removes.
	t.Run("deps remove", func(t *testing.T) {
		m, p := newOverlay(t, epicFieldDeps)
		if err := p.EpicDepAdd("e-one", "e-two"); err != nil {
			t.Fatal(err)
		}
		p.calls = nil
		// The scripted provider records rather than applies, so seed the edge on
		// the board the overlay reads.
		m.b.Epic("e-one").Deps = []string{"e-two"}
		rows := m.epicListRows(m.b.Epic("e-one"))
		if len(rows) != 1 || rows[0] != "e-two" {
			t.Fatalf("rows = %v, want [e-two]", rows)
		}
		cmd := m.epicListSelect(m.b.Epic("e-one"), rows)
		if cmd == nil {
			t.Fatal("selecting a dep queued no write")
		}
		cmd() // the provider is only reached when the queue's Cmd runs
		if len(p.calls) != 1 || p.calls[0] != "epicdeprm e-one e-two" {
			t.Errorf("calls = %v, want the REMOVAL — a dep row cannot re-add", p.calls)
		}
	})

	// meta wants key=value, splits on the FIRST `=`, and refuses anything else.
	t.Run("meta parse", func(t *testing.T) {
		m, _ := newOverlay(t, epicFieldMeta)
		if c := m.onEpicKey(keyMsg("a")); c != nil {
			_ = c
		}
		m.epic.input.SetValue("キーだけ")
		if cmd := m.onEpicKey(keyMsg("enter")); cmd != nil {
			t.Error("a meta value with no = queued a write")
		}
		if !m.statusErr {
			t.Error("a malformed meta entry was refused silently")
		}

		m.status, m.statusErr = "", false
		if c := m.onEpicKey(keyMsg("a")); c != nil {
			_ = c
		}
		m.epic.input.SetValue("note=a=b c")
		if cmd := m.onEpicKey(keyMsg("enter")); cmd == nil {
			t.Fatal("a valid k=v queued no write")
		}
		if m.statusErr {
			t.Errorf("a valid k=v was refused: %q", m.status)
		}
	})
}

// The list cursor must not be left past the end of a list the store is about to
// shrink — the rows only change when the re-read lands, ~150ms later.
// Removing a row is STORE-FIRST: the overlay renders the old rows for the
// whole round trip, so the cursor must hold its row until the re-read
// actually shrinks the list — recompute owns the pull-back. The old
// gesture-time clamp got both halves wrong: it moved the cursor while both
// rows were still on screen, and it ran before refuseWhileWriting, so a
// refused gesture still re-aimed the next ⏎ at a different row (found by
// review).
func TestEpicListCursorPullsBackWhenTheReReadShrinksTheRows(t *testing.T) {
	m := epicDepsListOnLastRow(t)
	rows := m.epicListRows(m.b.Epic("e-one"))
	if c := m.epicListSelect(m.b.Epic("e-one"), rows); c == nil {
		t.Fatal("the removal queued no write")
	}
	if m.epic.listIdx != 1 {
		t.Errorf("listIdx = %d — the cursor moved while the overlay still renders both rows", m.epic.listIdx)
	}

	// The re-read lands: the edge is gone and recompute pulls the cursor in.
	m.b.Epic("e-one").Deps = []string{"e-two"}
	m.recompute()
	if m.epic.listIdx != 0 {
		t.Errorf("listIdx = %d after the re-read shrank the rows, want 0", m.epic.listIdx)
	}
}

// The arm the review actually caught: labels rows are vocabUnion(task vocab,
// box labels), so a box label no open task carries IS its own row — removing
// it shrinks the list exactly like a dep, and this arm had no clamp at all.
// The cursor sat past the end after the re-read: no ▌ on any row, ⏎/x
// silently dead until ↑/↓.
func TestEpicLabelRemovalPullsTheCursorBackOnReRead(t *testing.T) {
	m, _ := storeFirstModel(t)
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	box := m.b.Epic("e-one")
	// TWO box-only labels: the scripted board has no task labels at all, so a
	// single row would leave the cursor at 0 and the clamp unexercised — the
	// first version of this test passed with the fix deleted (found by
	// review). Two rows put the cursor at 1 and the shrink leaves 1 row.
	box.Labels = append(box.Labels, "yyy-box-only", "zzz-box-only")
	m.epic.menuIdx = int(epicFieldLabels)
	if c := m.openEpicField(epicFieldLabels, m.b.Epic(m.epic.id)); c != nil {
		_ = c
	}
	rows := m.epicListRows(box)
	if len(rows) != 2 || rows[1] != "zzz-box-only" {
		t.Fatalf("rows = %v — want exactly the two box-only labels", rows)
	}
	m.epic.listIdx = 1
	if c := m.epicListSelect(box, rows); c == nil {
		t.Fatal("the removal queued no write")
	}

	// The re-read lands: the label is gone from the box, so its row is gone.
	box.Labels = box.Labels[:len(box.Labels)-1]
	m.recompute()
	if m.epic.listIdx != 0 {
		t.Errorf("listIdx = %d after the re-read shrank the rows to one, want 0", m.epic.listIdx)
	}
}

// The re-read can land while the overlay is parked in the `a` input; esc
// walks back into the list with the index untouched, so the clamp must not
// be gated on the list stage (found by review — the gated version regressed
// the deps arm the old gesture-time clamp happened to cover).
func TestEpicListCursorClampsEvenWhenTheReReadLandsMidInput(t *testing.T) {
	m := epicDepsListOnLastRow(t)
	rows := m.epicListRows(m.b.Epic("e-one"))
	if c := m.epicListSelect(m.b.Epic("e-one"), rows); c == nil {
		t.Fatal("the removal queued no write")
	}
	// `a` opens the add-input; the re-read lands while it is focused.
	if c := m.onEpicKey(keyMsg("a")); c == nil {
		t.Fatal("a did not open the add-input")
	}
	m.b.Epic("e-one").Deps = []string{"e-two"}
	m.recompute()
	// esc restores the list; the cursor must already be back in range.
	if c := m.onEpicKey(keyMsg("esc")); c != nil {
		_ = c
	}
	if m.epic.stage != stageList {
		t.Fatalf("esc did not return to the list stage")
	}
	if m.epic.listIdx != 0 {
		t.Errorf("listIdx = %d after a mid-input re-read, want 0", m.epic.listIdx)
	}
}

// A refused gesture must leave the cursor exactly where it was — "nothing
// happened" has to be the whole truth of it.
func TestARefusedEpicListRemovalDoesNotMoveTheCursor(t *testing.T) {
	m := epicDepsListOnLastRow(t)
	m.storeFirstUnread = true
	rows := m.epicListRows(m.b.Epic("e-one"))
	if c := m.epicListSelect(m.b.Epic("e-one"), rows); c != nil {
		t.Fatal("a refused removal must queue nothing")
	}
	if m.epic.listIdx != 1 {
		t.Errorf("listIdx = %d — the refused gesture moved the cursor", m.epic.listIdx)
	}
}

// Every epic write is STORE-FIRST: the board must not change before furrow
// answers. An optimistic apply here would mean ridge deciding what an epic write
// means, which is the whole thing this family exists to avoid.
func TestEpicWritesApplyNothingLocally(t *testing.T) {
	prov := newScriptedProvider(scriptedEpicBoard)
	m := New(prov, Options{})
	m.w, m.h = 240, 50
	m.recompute()
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	if m.epic == nil {
		t.Fatal("the overlay did not open")
	}

	// Rename it: type a new title and commit.
	m.epic.menuIdx = int(epicFieldTitle)
	if c := m.openEpicField(epicFieldTitle, m.b.Epic(m.epic.id)); c != nil {
		_ = c
	}
	m.epic.input.SetValue("改名した箱")
	cmd := m.onEpicKey(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("the rename queued no write")
	}
	if got := m.b.Epic("e-one").Title; got != "最初の箱" {
		t.Errorf("the board changed before furrow answered: title is %q", got)
	}
	if !strings.Contains(m.status, "waiting for furrow") {
		t.Errorf("status = %q — a store-first write must say what it waits for", m.status)
	}

	// A second gesture while that one is in flight is refused, not queued: the
	// overlay's rows still show the pre-write values, so the repeat would be
	// aimed at a board the user cannot see yet.
	before := len(m.pending)
	chooseLane(t, m, "standing")
	m.onEpicKey(keyMsg("enter"))
	if len(m.pending) != before {
		t.Errorf("a second epic write queued while one was in flight (%d → %d)", before, len(m.pending))
	}
	if !m.statusErr {
		t.Errorf("the refusal was not reported as an error: %q", m.status)
	}
}

// Every write funnel owns the status row. The two list-stage writes used to
// re-note their stage AFTER queueing, which erased the one thing the row had to
// say — that a write is pending and the values on screen are not it yet.
func TestEveryEpicWriteLeavesThePendingWriteOnTheStatusRow(t *testing.T) {
	cases := []struct {
		name  string
		drive func(*Model)
	}{
		{"dep add", func(m *Model) {
			m.epic.menuIdx = int(epicFieldDeps)
			if c := m.openEpicField(epicFieldDeps, m.b.Epic(m.epic.id)); c != nil {
				_ = c
			}
			if c := m.onEpicKey(keyMsg("a")); c != nil {
				_ = c
			}
			m.epic.input.SetValue("e-two")
			m.onEpicKey(keyMsg("enter"))
		}},
		{"meta add", func(m *Model) {
			m.epic.menuIdx = int(epicFieldMeta)
			if c := m.openEpicField(epicFieldMeta, m.b.Epic(m.epic.id)); c != nil {
				_ = c
			}
			if c := m.onEpicKey(keyMsg("a")); c != nil {
				_ = c
			}
			m.epic.input.SetValue("origin=テスト")
			m.onEpicKey(keyMsg("enter"))
		}},
		{"goal", func(m *Model) {
			m.epic.menuIdx = int(epicFieldGoal)
			if c := m.openEpicField(epicFieldGoal, m.b.Epic(m.epic.id)); c != nil {
				_ = c
			}
			m.epic.input.SetValue("新しいゴール")
			m.onEpicKey(keyMsg("enter"))
		}},
		{"lane", func(m *Model) {
			chooseLane(t, m, "standing")
			m.onEpicKey(keyMsg("enter"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := storeFirstModel(t)
			sliceOnEpicAxis(t, m, "e-one")
			press(m, "m")
			tc.drive(m)
			if len(m.pending) == 0 {
				t.Fatal("the gesture queued no write")
			}
			if !strings.Contains(m.status, "waiting for furrow") {
				t.Errorf("status = %q — a store-first write must leave the pending "+
					"write on the row, not the stage's key hints", m.status)
			}
		})
	}
}

// The window between the write LANDING and its re-read arriving: the queue is
// empty, but the overlay's rows are still the pre-write ones, so a toggle here
// recomputes from a stale value and a dep removal names an edge furrow already
// dropped.
func TestEpicGestureWaitsForTheReReadAfterAWriteLands(t *testing.T) {
	m, p := storeFirstModel(t)
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")

	goal := "着地するゴール"
	cmd := m.epicPatch("goal", board.EpicPatch{Goal: &goal})
	if cmd == nil {
		t.Fatal("the first write did not queue")
	}
	m.onPersistDone(cmd().(persistDoneMsg))
	if m.storeFirstInflight() {
		t.Fatal("setup: the queue should be empty once the write landed")
	}
	if !m.storeFirstUnread {
		t.Fatal("a landed store-first write was not marked unread")
	}

	before := len(p.calls)
	m.status, m.statusErr = "", false
	if c := m.epicPatch("goal", board.EpicPatch{Goal: &goal}); c != nil {
		t.Error("a second gesture queued before the re-read landed")
	}
	if len(p.calls) != before {
		t.Errorf("the store saw another call: %v", p.calls[before:])
	}
	if !m.statusErr || !strings.Contains(m.status, "re-read") {
		t.Errorf("status = %q — the refusal must say what it is waiting for", m.status)
	}

	// Once the re-read lands, gestures work again.
	m.onReloadDone(reloadDoneMsg{})
	if m.storeFirstUnread {
		t.Error("the applied re-read did not clear the window")
	}
	if c := m.epicPatch("goal", board.EpicPatch{Goal: &goal}); c == nil {
		t.Error("the overlay stayed locked after the re-read landed")
	}
}

// Which provider method each gesture reaches, and with what. Nothing pinned this
// before: every assertion went through the board or the status row, so an
// overlay that called EpicSet where it meant EpicMove — or moved the
// wrong box — was green. scriptedProvider records exactly this.
func TestEachEpicGestureReachesItsOwnProviderCall(t *testing.T) {
	cases := []struct {
		name  string
		box   string // "" = e-one
		want  string
		drive func(*Model)
	}{
		{"retitle", "", "epicset e-one", func(m *Model) {
			m.epic.menuIdx = int(epicFieldTitle)
			if c := m.openEpicField(epicFieldTitle, m.b.Epic(m.epic.id)); c != nil {
				_ = c
			}
			m.epic.input.SetValue("改名した箱")
			m.onEpicKey(keyMsg("enter"))
		}},
		{"a move carries the reason", "", "epicmove e-one shortlist note=ユーザー依頼", func(m *Model) {
			chooseLane(t, m, "shortlist")
			m.epic.input.SetValue("ユーザー依頼")
			m.onEpicKey(keyMsg("enter"))
		}},
		{"a move with no reason", "", "epicmove e-one active note=", func(m *Model) {
			chooseLane(t, m, "active")
			m.onEpicKey(keyMsg("enter"))
		}},
		{"dep add", "", "epicdep e-one e-two", func(m *Model) {
			m.epic.menuIdx = int(epicFieldDeps)
			if c := m.openEpicField(epicFieldDeps, m.b.Epic(m.epic.id)); c != nil {
				_ = c
			}
			if c := m.onEpicKey(keyMsg("a")); c != nil {
				_ = c
			}
			m.epic.input.SetValue("e-two")
			m.onEpicKey(keyMsg("enter"))
		}},
		// Two closed lanes, and only the done one is `epic done`'s.
		{"finish", "", "epicdone e-one", func(m *Model) { closeThrough(t, m, "achieved") }},
		{"drop", "", "epicmove e-one dropped note=", func(m *Model) { closeThrough(t, m, "dropped") }},
		{"the way back", "e-shut", "epicmove e-shut someday note=", func(m *Model) {
			chooseLane(t, m, "someday")
			m.onEpicKey(keyMsg("enter"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, p := storeFirstModel(t)
			id := tc.box
			if id == "" {
				id = "e-one"
			}
			if id == "e-one" {
				sliceOnEpicAxis(t, m, id)
				press(m, "m")
			} else {
				// A closed box is not on the panel's default axis, which is the
				// point of the scope toggle — reach it the way `z` does.
				m.sliceEpicAll = true
				sliceOnEpicAxis(t, m, id)
				press(m, "m")
			}
			before := *m.b.Epic(id)
			tc.drive(m)

			if len(m.pending) != 1 {
				t.Fatalf("pending = %d, want exactly one queued write", len(m.pending))
			}
			if _, err := m.pending[0].run(); err != nil {
				t.Fatalf("the queued write failed: %v", err)
			}
			if len(p.calls) != 1 || p.calls[0] != tc.want {
				t.Errorf("provider calls = %v, want [%s]", p.calls, tc.want)
			}
			// Store-first for EVERY gesture, not just the retitle: the board must
			// be untouched until the re-read.
			if got := *m.b.Epic(id); got.Title != before.Title || got.Goal != before.Goal ||
				got.Lane != before.Lane || !got.ClosedAt.Equal(before.ClosedAt) ||
				len(got.Deps) != len(before.Deps) ||
				len(got.Labels) != len(before.Labels) || len(got.Repos) != len(before.Repos) {
				t.Errorf("the board changed before furrow answered:\n got %+v\nwant %+v", got, before)
			}
		})
	}
}

// An empty patch would be exit 2 from furrow; it must never reach the queue.
func TestEpicEmptyPatchNeverQueues(t *testing.T) {
	m := boardModel(t, 240, 50)
	sliceOnEpicAxis(t, m, "e-c4mt")
	press(m, "m")
	if cmd := m.epicPatch("noop", board.EpicPatch{}); cmd != nil {
		t.Error("an empty patch queued a write")
	}
	if !m.statusErr {
		t.Error("an empty patch was refused silently")
	}
}

// `epic set --title ""` is exit 2 and the title has no clearing form, unlike
// the goal (--clear-goal).
func TestEpicTitleRefusesEmptyWhileGoalClears(t *testing.T) {
	m := boardModel(t, 240, 50)
	sliceOnEpicAxis(t, m, "e-c4mt")
	press(m, "m")

	m.epic.menuIdx = int(epicFieldTitle)
	if c := m.openEpicField(epicFieldTitle, m.b.Epic(m.epic.id)); c != nil {
		_ = c
	}
	m.epic.input.SetValue("")
	if cmd := m.onEpicKey(keyMsg("enter")); cmd != nil {
		t.Error("an empty title queued a write")
	}
	if !m.statusErr {
		t.Error("an empty title was refused silently")
	}

	m.status, m.statusErr = "", false
	m.epic.menuIdx = int(epicFieldGoal)
	if c := m.openEpicField(epicFieldGoal, m.b.Epic(m.epic.id)); c != nil {
		_ = c
	}
	m.epic.input.SetValue("")
	if cmd := m.onEpicKey(keyMsg("enter")); cmd == nil {
		t.Error(`an empty goal must queue the clear — --clear-goal is furrow's clearing form`)
	}
}

// ⏎ on a box input's seed writes nothing — the task overlay's rule, for the
// same reason (t-vamc: an unchanged ⏎ reverted another session's retitle of
// a box).
func TestEpicInputOnItsSeedWritesNothing(t *testing.T) {
	m := boardModel(t, 240, 50)
	sliceOnEpicAxis(t, m, "e-c4mt")
	press(m, "m")
	box := *m.b.Epic("e-c4mt")
	for _, f := range []epicField{epicFieldTitle, epicFieldGoal} {
		m.status, m.statusErr = "", false
		m.epic.menuIdx = int(f)
		m.openEpicField(f, m.b.Epic("e-c4mt"))
		if cmd := m.onEpicKey(keyMsg("enter")); cmd != nil {
			t.Errorf("%s: ⏎ on the seed queued a write", epicFieldName(f))
		}
		if m.epic.stage != stageMenu || m.statusErr || !strings.Contains(m.status, "unchanged") {
			t.Errorf("%s: stage %d status %q (err %v)", epicFieldName(f), m.epic.stage, m.status, m.statusErr)
		}
	}
	if got := *m.b.Epic("e-c4mt"); got.Title != box.Title || got.Goal != box.Goal {
		t.Errorf("the box changed: %q / %q", got.Title, got.Goal)
	}
}

// The new box carries its title alone: a filter's repo is not the box's to
// have, since a box has the repos its tasks name. It enters the default lane.
func TestEpicNewCreatesTheBoxInTheDefaultLane(t *testing.T) {
	m := New(memstore.New(), Options{})
	m.w, m.h = 240, 50
	m.recompute()
	m.ti.SetValue("repo:tomo/kyushu-trip")
	m.applyFilter("repo:tomo/kyushu-trip")
	m.toggleSlice()
	m.sliceField = sliceEpic
	if cmd := m.onSliceKey(keyMsg("A")); cmd == nil {
		t.Fatal("A on the epic axis did not focus the new-box input")
	}
	if m.epic == nil || !m.epic.creating {
		t.Fatal("A did not open the new-box modal")
	}
	m.epic.input.SetValue("薪ストーブ導入")
	cmd := m.onEpicNewKey(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("the new box queued no write")
	}
	msg, ok := cmd().(persistDoneMsg)
	if !ok {
		t.Fatal("the new box did not produce a persist result")
	}
	if msg.err != nil {
		t.Fatalf("the fixture refused the box: %v", msg.err)
	}
	m.onPersistDone(msg)

	var got *board.EpicInfo
	for _, e := range m.b.Epics() {
		if e.Title == "薪ストーブ導入" {
			box := e
			got = &box
		}
	}
	if got == nil {
		t.Fatal("the created box is not on the board after the write landed")
	}
	if len(got.SlotRepos)+len(got.Repos) != 0 || !got.Lane.Default {
		t.Errorf("the new box is %+v, want no repo and the default lane", got)
	}
}

// A refused epic add must hand the typed title back by reopening the modal —
// the write is store-first, so nothing on the board even hints the title
// existed. The quick add has kept this contract since t-74y3; the epic add
// closed the modal before queueing and ate the title (found by review).
func TestARefusedEpicAddReopensTheModalWithTheTitle(t *testing.T) {
	m, p := storeFirstModel(t)
	p.epicErr, p.epicFailAt = errors.New("board is read-only"), 1
	sliceOnEpicAxis(t, m, "e-one")
	if cmd := m.onSliceKey(keyMsg("A")); cmd == nil {
		t.Fatal("A on the epic axis did not focus the new-box input")
	}
	m.epic.input.SetValue("薪ストーブ導入")
	cmd := m.onEpicNewKey(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("the new box queued no write")
	}
	if m.epic != nil {
		t.Fatal("the modal closes while the write is in flight — store-first shows nothing early")
	}
	if c := m.onPersistDone(cmd().(persistDoneMsg)); c != nil {
		_ = c
	}

	if m.mode != modeEpic || m.epic == nil || !m.epic.creating {
		t.Fatal("the refusal must reopen the new-box modal")
	}
	if got := m.epic.input.Value(); got != "薪ストーブ導入" {
		t.Fatalf("reopened title = %q, want the typed text back", got)
	}
	if !m.statusErr {
		t.Error("the refusal must surface as an error")
	}
}

// The reopened modal's own ⏎ must survive the rollback window: the guard has
// to fire BEFORE the modal closes, or the queue's refusal lands with m.epic
// already nil and the title is eaten a second time — exactly on the
// reopened-after-refusal retry (found by review).
func TestEpicAddRetryInsideTheRollbackWindowKeepsTheModal(t *testing.T) {
	m, _ := storeFirstModel(t)
	sliceOnEpicAxis(t, m, "e-one")
	if cmd := m.onSliceKey(keyMsg("A")); cmd == nil {
		t.Fatal("A on the epic axis did not focus the new-box input")
	}
	m.epic.input.SetValue("薪ストーブ導入")
	m.rollingBack = true
	if cmd := m.onEpicNewKey(keyMsg("enter")); cmd != nil {
		t.Fatal("⏎ inside the rollback window must queue nothing")
	}
	if m.mode != modeEpic || m.epic == nil || !m.epic.creating {
		t.Fatal("the refused ⏎ closed the modal")
	}
	if got := m.epic.input.Value(); got != "薪ストーブ導入" {
		t.Fatalf("title = %q — the typed text did not survive the refusal", got)
	}
	if len(m.pending) != 0 {
		t.Fatal("nothing may queue inside the window")
	}
	// The window closes; the same ⏎ now goes through.
	m.rollingBack = false
	if cmd := m.onEpicNewKey(keyMsg("enter")); cmd == nil {
		t.Fatal("⏎ after the window closed did not queue the add")
	}
}

// A refusal landing after the user moved on must not steal the newer mode —
// the reopen arrives ~100ms after the ⏎, and by then another overlay may own
// the keyboard (the quick add pins the same rule).
func TestARefusedEpicAddDoesNotStealANewerMode(t *testing.T) {
	m, p := storeFirstModel(t)
	p.epicErr, p.epicFailAt = errors.New("board is read-only"), 1
	sliceOnEpicAxis(t, m, "e-one")
	if cmd := m.onSliceKey(keyMsg("A")); cmd == nil {
		t.Fatal("A on the epic axis did not focus the new-box input")
	}
	m.epic.input.SetValue("薪ストーブ導入")
	cmd := m.onEpicNewKey(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("the new box queued no write")
	}
	// Before the refusal lands, the user reopens the box overlay on a row.
	press(m, "m")
	if m.epic == nil || m.epic.creating {
		t.Fatal("m did not open the box overlay")
	}
	if c := m.onPersistDone(cmd().(persistDoneMsg)); c != nil {
		_ = c
	}
	if m.epic == nil || m.epic.creating || m.mode != modeEpic {
		t.Error("the reopen stole the overlay the user had moved into")
	}
}

// A reload (or another machine's sync) can drop the box the overlay is holding.
// The next keystroke must close the overlay and say so, not panic.
func TestEpicOverlaySurvivesTheBoxLeavingTheBoard(t *testing.T) {
	prov := newScriptedProvider(scriptedEpicBoard)
	m := New(prov, Options{})
	m.w, m.h = 240, 50
	m.recompute()
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	if m.epic == nil {
		t.Fatal("the overlay did not open")
	}

	// The store's truth loses the box, and a reconcile lands.
	prov.truth = func() *board.Board {
		return board.NewBoard(
			[]*board.Task{{ID: "t-a", Title: "a", Status: "ready", Priority: 10}},
			board.EpicInfo{ID: "e-two", Title: "二番目の箱", Repos: []string{"lab/lab"}, SlotRepos: []string{"lab/lab"}, Lane: board.FixtureEpicLane("active")},
		)
	}
	if err := prov.Reload(); err != nil {
		t.Fatal(err)
	}
	m.reload()

	press(m, "j") // any key at all
	if m.epic != nil {
		t.Error("the overlay stayed open on a box that is no longer served")
	}
	if !m.statusErr || !strings.Contains(m.status, "e-one") {
		t.Errorf("status = %q — it must name the box that vanished", m.status)
	}
}

// Inside the rollback window every write path refuses, and the refusal must
// survive: the gesture's own "waiting for furrow" note would otherwise erase the
// one message telling the user their board is showing state the store rejected.
func TestEpicWriteRefusedInsideTheRollbackWindowKeepsTheReason(t *testing.T) {
	m, _ := storeFirstModel(t)
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	if m.epic == nil {
		t.Fatal("the overlay did not open")
	}
	m.rollingBack = true

	goal := "巻き戻し中に書こうとするゴール"
	if cmd := m.epicPatch("goal", board.EpicPatch{Goal: &goal}); cmd != nil {
		t.Error("a write queued inside the rollback window")
	}
	if len(m.pending) != 0 {
		t.Errorf("pending = %d, want 0 — the write must not be queued", len(m.pending))
	}
	if !m.statusErr {
		t.Errorf("status = %q — the refusal must stay an error row", m.status)
	}
	if !strings.Contains(m.status, "rolling back") {
		t.Errorf("status = %q — the rollback reason was overwritten by the gesture's own note", m.status)
	}
}

// A box's typed draft must survive the window too. The store-first funnel
// refuses late enough that the Commit branch has already blurred and dropped
// the stage, so the goal the user was writing would be gone — the same defect
// the task overlay's inputs had (t-6fvd), on the box side.
func TestEpicInputKeepsItsDraftInsideTheRollbackWindow(t *testing.T) {
	m, _ := storeFirstModel(t)
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	if m.epic == nil {
		t.Fatal("the overlay did not open")
	}
	m.epic.menuIdx = int(epicFieldGoal)
	press(m, "enter")
	if m.epic.stage != stageInput {
		t.Fatalf("the goal input did not open: stage=%d", m.epic.stage)
	}

	draft := "巻き戻し中に書こうとするゴール"
	m.epic.input.SetValue(draft)
	m.rollingBack = true
	press(m, "enter")

	if len(m.pending) != 0 {
		t.Errorf("pending = %d, want 0 — the write must not be queued", len(m.pending))
	}
	if m.epic == nil || m.epic.stage != stageInput {
		t.Fatal("the input must stay open — a closed one loses the draft")
	}
	if got := m.epic.input.Value(); got != draft {
		t.Errorf("the draft was eaten by the refusal: %q", got)
	}
	if !m.statusErr {
		t.Error("the refusal must land on the status row")
	}
}

// The frames a regression could blank. Each string below is the reason its
// -demo exists, so an overlay that renders an empty box still fails here.
func TestEpicDemoFramesCarryWhatTheyExistFor(t *testing.T) {
	cases := []struct {
		demo string
		want []string
	}{
		// The panel: the ▶/▷ lane marks and the keys only its note can
		// advertise (`?` cannot be typed inside a modal).
		// …and the waiting mark, on the fixture's one waiting box (furrow #321).
		{"sliceepic", []string{glyphEpicActive, glyphEpicNamed, "1/2 " + glyphWaiting, "manages the box", "new box"}},
		// The menu: the derived lines furrow owns, and the lane.
		{"epic", []string{"box e-c4mt", "0/1 done", "repos tomo/kyushu-trip",
			"shortlist", "meta", "origin,season"}},
		// The lane list: the box's own lane ticked, and the full one saying so.
		{"epiclane", []string{"box e-c4mt", "lane — where this box stands", "● " + glyphEpicNamed + " shortlist",
			"active — kyushu-trip is at its limit of 2 active (e-9wtv, e-fw2m)", "⏎ moves it there"}},
		// The deps list: all THREE resolutions in one frame, each with the word
		// furrow uses for it. The ids are paired with their words on purpose —
		// asserting "e-2b7h" and "(closed)" separately passes even when they
		// land on different rows, which is how the old two-way version of this
		// test went vacuous the moment a third row appeared.
		{"epiclist", []string{"open this box after those close", "e-fw2m (6/18)",
			"夏キャンプ 2026 — 装備の棚卸しと積み方の確定 (closed)", "e-x0k9 (missing)"}},
		// The reason input: it is the confirm step AND the audit trail.
		{"epicreason", []string{"shortlist → active — who asked, and why", "ユーザー依頼", "⏎ apply"}},
		// The new-box modal says where the box goes and where its repos come from.
		{"epicnew", []string{"new box", "薪ストーブ導入", "enters someday · its repos are the ones its tasks name", "⏎ creates"}},
		// The close gate, on the ACTIVE box so one frame proves both halves the
		// gate owes: furrow closes a box with open members at exit 0, and
		// closing the active one vacates its repo slot in the same write.
		// Every string here is BODY text — the status line repeats some of it,
		// and an assertion the note alone satisfies pins nothing about the
		// panel (found by review).
		{"epicdone", []string{"box e-fw2m", "close this box — achieved", "12 still open under it",
			"an open lane reopens it", "vacates its repo slot"}},
		// The same gate on a box with a PARKED member: the count is furrow's
		// open_members set, so the icebox member is named as parked and NOT
		// folded into "still open" the way Total − Done (4) would (t-321c).
		// The last string is the status line's, pinned here on purpose: the
		// note is worded by stillOpen, the panel by its own format, and a
		// note reverted to Total − Done stayed green under the body strings
		// alone (found by review).
		{"epicdoneparked", []string{"box e-p3dx", "close this box", "3 still open under it",
			"and 1 parked in a terminal lane other", "close e-p3dx as achieved — 1/5 done, 3 still open, 1 parked"}},
		// The way back, and the menu that offers it: the only frames that reach a
		// CLOSED box at all — which takes the widened epic axis to find.
		{"epicreopen", []string{"box e-2b7h", "achieved → someday — who asked, and why"}},
		{"epicshut", []string{"box e-2b7h", "achieved — closed 2026-07-15", "no repo — its tasks give it one"}},
		// The widened axis itself: the closed marker LEADING the row (it used to
		// ride the suffix, where the title's ellipsis hid it), the scope line
		// counting what the narrow population leaves out, and the note saying
		// which scope is in force.
		{"sliceepicall", []string{"open + closed", "z scope",
			glyphDone + " 夏キャンプ", "6 open · 2 closed"}},
		// The derived line on the waiting box (furrow #321), which the `epic`
		// demo's rich box cannot carry: stuck and waiting are exclusive.
		{"epicwaiting", []string{"box e-m8kd", "1/2 done · waiting until 2027-03-31 (t-w7ne)"}},
		// The record half: the body stage carries the line furrow appends for
		// a move, the note input its typed paragraph.
		{"epicbody", []string{"box e-fw2m", "body — the box's own record", "shortlist → active — ", "a append a paragraph · e $EDITOR · g/G ^u/^d page · esc back"}},
		{"epicbodybusy", []string{"box e-fw2m", "edit body e-fw2m — the last store-first write landed", "esc out, then r"}},
		{"epicnote", []string{"box e-fw2m", "append note — one paragraph onto the box's record", "予約 3 件確定"}},
	}
	for _, tc := range cases {
		t.Run(tc.demo, func(t *testing.T) {
			out := strings.Join(dumpFrame(t, 240, 40, tc.demo), "\n")
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("-demo %s lost %q", tc.demo, want)
				}
			}
		})
	}
}

// scriptedEpicBoard is a two-box board for the store-first assertions: the
// scripted provider records calls and never applies them, which is exactly the
// "furrow has not answered yet" state.
func scriptedEpicBoard() *board.Board {
	return board.NewBoard(
		[]*board.Task{{ID: "t-a", Title: "a", Status: "ready", Priority: 10, Repos: []string{"lab/lab"}}},
		board.EpicInfo{ID: "e-one", Title: "最初の箱", Repos: []string{"lab/lab"}, SlotRepos: []string{"lab/lab"}, Total: 1},
		board.EpicInfo{ID: "e-two", Title: "二番目の箱", Repos: []string{"lab/lab"}, SlotRepos: []string{"lab/lab"}, Lane: board.FixtureEpicLane("active")},
		// The closed box. It stays out of Epics(), so no test that walks the
		// panel sees it — but Epic() resolves it, which is the only way the
		// way back has anything to aim at.
		board.EpicInfo{ID: "e-shut", Title: "閉じた箱", Repos: []string{"lab/lab"}, SlotRepos: []string{"lab/lab"},
			Lane: board.FixtureEpicLane("achieved"), ClosedAt: time.Date(2026, 7, 15, 9, 12, 7, 0, time.UTC)},
	)
}

// The landing note's disclosure keeps furrow's three answers apart — nil
// (could not read) is never rendered as "none" — names the recurring member,
// and caps the id list so a long tail still fits one status line.
func TestLeftOpenLineKeepsUnknownNoneAndSomeApart(t *testing.T) {
	// furrow's default ids (7 cells): the lists' cell budgets name six open
	// members and two recurring ones of that width.
	long := make([]board.EpicOpenMember, 8)
	for i := range long {
		long[i] = board.EpicOpenMember{ID: fmt.Sprintf("t-%05d", i), Status: "backlog"}
	}
	long[7].Repeat = "FREQ=WEEKLY"
	allRecur := make([]board.EpicOpenMember, 8)
	for i := range allRecur {
		allRecur[i] = board.EpicOpenMember{ID: fmt.Sprintf("t-%05d", i), Status: "inbox", Repeat: "FREQ=WEEKLY"}
	}
	cases := []struct {
		name string
		left []board.EpicOpenMember
		want string
	}{
		{"unreadable", nil, "left open: unknown — furrow could not read the board after the close"},
		{"none", []board.EpicOpenMember{}, "nothing left open"},
		{"some, one recurring", []board.EpicOpenMember{
			{ID: "t-a", Status: "backlog"}, {ID: "t-b", Status: "inbox", Repeat: "FREQ=WEEKLY"},
		}, "left open 2: t-a, t-b — 1 recur (t-b): each close mints the successor under this closed box until it is re-filed"},
		{"capped", long, "left open 8: t-00000, t-00001, t-00002, t-00003, t-00004, t-00005 +2 more — 1 recur (t-00007): each close mints the successor under this closed box until it is re-filed"},
		{"all recur", allRecur, "left open 8: t-00000, t-00001, t-00002, t-00003, t-00004, t-00005 +2 more — all 8 recur: each close mints the successor under this closed box until it is re-filed"},
		{"capped recur", append(append([]board.EpicOpenMember{}, allRecur[:3]...), board.EpicOpenMember{ID: "t-0000x", Status: "inbox"}),
			"left open 4: t-00000, t-00001, t-00002, t-0000x — 3 recur (t-00000, t-00001 +1 more): each close mints the successor under this closed box until it is re-filed"},
	}
	for _, tc := range cases {
		if got := leftOpenLine(tc.left); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
	// The floor. furrow's ids are `t-` + ids.width, 5 by default (7 cells)
	// and the board's to raise without a ceiling, and the member count has
	// no cap: the pin takes every width from 5 to 100 with a four-digit
	// count (projects: width 4; ridge-test: 5), behind a lead whose id is
	// as wide. The widest shape is every member recurring but one (both
	// lists named); all recurring folds the second list.
	for width := 5; width <= 100; width++ {
		for _, shape := range []struct {
			name string
			mk   func(i int) board.EpicOpenMember
		}{
			{"all but one recur", func(i int) board.EpicOpenMember {
				r := "FREQ=WEEKLY"
				if i == 0 {
					r = ""
				}
				return board.EpicOpenMember{ID: fmt.Sprintf("t-%0*d", width, i), Status: "inbox", Repeat: r}
			}},
			{"all recur", func(i int) board.EpicOpenMember {
				return board.EpicOpenMember{ID: fmt.Sprintf("t-%0*d", width, i), Status: "inbox", Repeat: "FREQ=WEEKLY"}
			}},
		} {
			wide := make([]board.EpicOpenMember, 9999)
			for i := range wide {
				wide[i] = shape.mk(i)
			}
			if line := fmt.Sprintf("epic done e-%0*d · ", width, 0) + leftOpenLine(wide); lg.Width(line) > 240 {
				t.Errorf("%s, ids.width %d: the landing note overflows the floor: %d cells: %q", shape.name, width, lg.Width(line), line)
			}
		}
	}
	// An id wider than a list's budget is counted, not named.
	wideID := []board.EpicOpenMember{{ID: "t-" + strings.Repeat("9", 60), Status: "inbox"}, {ID: "t-" + strings.Repeat("8", 60), Status: "inbox", Repeat: "FREQ=WEEKLY"}}
	if got, want := leftOpenLine(wideID), "left open 2 — 1 recur: each close mints the successor under this closed box until it is re-filed"; got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// The disclosure reaches the status line when the close LANDS — after the
// label, beside the previous-active suggestion when the box held the slot —
// so what furrow answered is on screen, not only in the debug log.
// Closing the ACTIVE box adds furrow's previous-active chip AFTER the
// disclosure: the row is cut at its right, and the chip's title is of any
// width, so the order decides whether the recur clause or the chip's title
// is what a long title costs (t-y4m3).
func TestEpicCloseNotePutsThePreviousChipAfterTheDisclosure(t *testing.T) {
	m, p := storeFirstModel(t)
	p.epicLeft = []board.EpicOpenMember{{ID: "t-a", Status: "ready", Repeat: "FREQ=WEEKLY"}}
	p.epicPrev = board.EpicPrevious{ID: "e-prev", Title: strings.Repeat("前の箱", 30)}
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	// A live store's gate opens on a re-read (openCloseGate), which swaps
	// the board: the lane goes on the board the ⏎ then reads.
	if c := chooseLane(t, m, "achieved"); c != nil {
		m.Update(c())
	}
	m.b.Epic("e-one").Lane = board.FixtureEpicLane("active")
	cmd := m.onEpicKey(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("the close queued no write")
	}
	m.onPersistDone(cmd().(persistDoneMsg))
	want := "epic done e-one · left open 1: t-a — all 1 recur: each close mints the successor under this closed box until it is re-filed · previous: e-prev " + strings.Repeat("前の箱", 30)
	if m.status != want {
		t.Errorf("status = %q, want %q", m.status, want)
	}
	if row := ansiStrip(m.statusLine()); !strings.Contains(row, "all 1 recur") || !strings.Contains(row, "previous: e-prev") {
		t.Errorf("the row must keep the recur clause and the chip's id, losing only the chip's title: %q", row)
	}
}

func TestEpicCloseNoteCarriesWhatTheStoreLeftOpen(t *testing.T) {
	m, p := storeFirstModel(t)
	p.epicLeft = []board.EpicOpenMember{{ID: "t-a", Title: "a", Status: "ready"}}
	sliceOnEpicAxis(t, m, "e-one")
	press(m, "m")
	cmd := closeThrough(t, m, "achieved")
	if cmd == nil {
		t.Fatal("the close queued no write")
	}
	m.onPersistDone(cmd().(persistDoneMsg))
	if want := "epic done e-one · left open 1: t-a"; m.status != want {
		t.Errorf("status = %q, want %q", m.status, want)
	}
}

// A box in a closed lane can go to the other closed one. Nothing closes, and
// furrow answers such a move without open_members: neither the gate nor the
// landing note may speak of a close, or of a board furrow could not read.
func TestAMoveBetweenClosedLanesIsNotWordedAsAClose(t *testing.T) {
	m, _ := storeFirstModel(t)
	m.sliceEpicAll = true
	sliceOnEpicAxis(t, m, "e-shut")
	press(m, "m")
	if read := chooseLane(t, m, "dropped"); read != nil {
		if said := ansiStrip(m.renderEpicConfirm(m.b.Epic("e-shut"), 72)) + m.status; strings.Contains(said, "close ") {
			t.Errorf("the gate words a close while it reads: %s", said)
		}
		m.Update(read())
	}
	gate := ansiStrip(m.renderEpicConfirm(m.b.Epic("e-shut"), 72)) + m.status
	if !strings.Contains(gate, "closes nothing") || strings.Contains(gate, "close this box") || strings.Contains(gate, "still open") {
		t.Errorf("the gate words a close: %s", gate)
	}
	cmd := m.onEpicKey(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("the move queued no write")
	}
	m.onPersistDone(cmd().(persistDoneMsg))
	if want := "epic move e-shut dropped"; !strings.HasPrefix(m.status, want) || strings.Contains(m.status, "left open") {
		t.Errorf("status = %q, want %q and no disclosure", m.status, want)
	}
}

// A lane made a closed one under its boxes (epic.lanes.closed) leaves them
// closed with no stamp, and furrow serves `closed: null`.
func TestAClosedBoxWithNoStampShowsNoDay(t *testing.T) {
	m := boardModel(t, 240, 50)
	box := board.EpicInfo{ID: "e-x", Title: "箱", Lane: board.FixtureEpicLane("achieved")}
	if got := ansiStrip(m.boxHead(&box)); got != "e-x 箱  closed" {
		t.Errorf("head = %q", got)
	}
	if got := epicLaneCell(&box); got != "achieved — closed" {
		t.Errorf("lane cell = %q", got)
	}
	box.ClosedAt = time.Date(2026, 7, 15, 3, 0, 0, 0, time.UTC)
	if got := epicLaneCell(&box); got != "achieved — closed 2026-07-15" {
		t.Errorf("lane cell = %q", got)
	}
}

// The close's landing note has a headless frame: the disclosure leads and
// the previous-active chip's long title is what the 240-cell row loses.
func TestEpicDoneLeftDemoKeepsTheDisclosureOnTheRow(t *testing.T) {
	out, err := New(memstore.New(), Options{}).Dump(240, 40, "epicdoneleft", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "left open 8:") || !strings.Contains(out, "all 8 recur: each close mints the successor") || !strings.Contains(out, "· previous: e-") {
		t.Errorf("-demo epicdoneleft must keep the disclosure and the chip's id on the row:\n%s", out)
	}
}
