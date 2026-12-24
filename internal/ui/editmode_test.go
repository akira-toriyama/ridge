package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/akira-toriyama/ridge/internal/board"
	"github.com/akira-toriyama/ridge/internal/store/memstore"
)

func press(m *Model, keys ...string) {
	for _, k := range keys {
		m.Update(keyMsg(k))
	}
}

func keyMsg(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	}
	return tea.KeyPressMsg{Code: rune(k[0]), Text: k}
}

// drainPersists runs every queued write to completion, the way the program
// loop would, so a test can assert on the store-visible outcome. An EMPTY
// queue fails the test: every caller just performed an edit that must reach
// the store, and a silent no-op here once hid the entire edit-overlay persist
// path being deleted — the mutation survived the old helper.
func drainPersists(m *Model, t *testing.T) {
	t.Helper()
	if !m.inflight && len(m.pending) == 0 {
		t.Fatal("nothing was queued — the edit never reached the store-write path")
	}
	for i := 0; i < 32 && (m.inflight || len(m.pending) > 0); i++ {
		cmd := m.firePersist()
		if cmd == nil {
			break
		}
		m.Update(cmd())
	}
	if m.inflight || len(m.pending) > 0 {
		t.Fatal("the persist queue did not drain")
	}
}

func editModel(t *testing.T, id string) *Model {
	t.Helper()
	m := boardModel(t, 240, 50)
	if !m.selectID(id, false) {
		t.Fatalf("could not select %s", id)
	}
	m.enterEdit()
	if m.mode != modeEdit || m.edit == nil {
		t.Fatal("enterEdit did not open the overlay")
	}
	return m
}

func TestEnterEditsWithPeekAndMovesWithout(t *testing.T) {
	// Board, no peek: Enter is move mode — the muscle memory stays.
	m := boardModel(t, 240, 50)
	press(m, "enter")
	if m.mode != modeMove {
		t.Errorf("board Enter without a peek must lift the card, mode=%d", m.mode)
	}
	press(m, "esc")

	// Peek open: Enter edits.
	m.peekOpen = true
	press(m, "enter")
	if m.mode != modeEdit {
		t.Errorf("board Enter with the peek open must edit, mode=%d", m.mode)
	}
	press(m, "esc")

	// Table rows: Enter edits (GitHub's Enter = cell editing).
	m2 := boardModel(t, 240, 50)
	m2.view = viewTable
	press(m2, "enter")
	if m2.mode != modeEdit {
		t.Errorf("table Enter must edit, mode=%d", m2.mode)
	}
}

func TestEditValuePickAppliesAndPersists(t *testing.T) {
	m := editModel(t, "t-9sa6")
	m.edit.menuIdx = int(fieldValue)
	press(m, "enter") // open the picker
	if m.edit.stage != stageGate {
		t.Fatalf("stage = %d, want pick", m.edit.stage)
	}
	press(m, "3")
	if got := m.b.Task("t-9sa6").Value; got != 3 {
		t.Errorf("value = %d, want 3 (optimistic apply)", got)
	}
	if m.edit.stage != stageMenu {
		t.Error("a pick must return to the menu")
	}
	drainPersists(m, t)

	// 0 clears.
	m.edit.menuIdx = int(fieldValue)
	press(m, "enter", "0")
	if got := m.b.Task("t-9sa6").Value; got != 0 {
		t.Errorf("value = %d, want cleared", got)
	}
	drainPersists(m, t)
}

func TestEditLabelToggleRoundTrips(t *testing.T) {
	m := editModel(t, "t-9sa6") // labels: [ui]
	m.edit.menuIdx = int(fieldLabels)
	press(m, "enter")
	rows := m.editListRows(m.b.Task("t-9sa6"))
	idx := -1
	for i, r := range rows {
		if r == "bbq" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("label vocabulary %v lacks ui", rows)
	}
	m.edit.listIdx = idx
	press(m, "x")
	if slices.Contains(m.b.Task("t-9sa6").Labels, "bbq") {
		t.Error("toggling an owned label must remove it")
	}
	press(m, "x")
	if !slices.Contains(m.b.Task("t-9sa6").Labels, "bbq") {
		t.Error("toggling again must add it back")
	}
	drainPersists(m, t)
}

func TestEditEpicFileAndUnfile(t *testing.T) {
	m := editModel(t, "t-ehk7") // unfiled in the fixture
	m.edit.menuIdx = int(fieldEpic)
	press(m, "enter")
	m.edit.listIdx = 1 // the row under `(unfiled)`: the first open box
	press(m, "enter")
	if got, want := m.b.Task("t-ehk7").Epic, m.b.Epics()[0].ID; got != want {
		t.Errorf("epic = %q, want %s", got, want)
	}
	drainPersists(m, t)

	m.edit.menuIdx = int(fieldEpic)
	press(m, "enter") // reopen: the cursor lands on the CURRENT epic, not on row 0
	if m.edit.listIdx != 1 {
		t.Fatalf("listIdx = %d, want the current epic's row", m.edit.listIdx)
	}
	press(m, "up", "enter") // row 0 = (unfiled), one deliberate step away
	if got := m.b.Task("t-ehk7").Epic; got != "" {
		t.Errorf("epic = %q, want unfiled", got)
	}
	drainPersists(m, t)
}

// A note applied while an earlier write is still in flight lands once: the
// queue answers nil for a write it merely queued, and reading that nil as a
// refusal kept the overlay open over an appended paragraph, so the next ⏎
// appended it again (found by review — the status row is the refusal).
func TestNoteBehindAnInFlightWriteClosesAndAppendsOnce(t *testing.T) {
	m := editModel(t, "t-9sa6")
	m.edit.menuIdx = int(fieldValue)
	press(m, "enter", "3") // a write now in flight, undrained
	press(m, "esc")
	if m.edit != nil || !m.inflight {
		t.Fatalf("setup: a write must be in flight with the overlay closed (edit=%v inflight=%v)", m.edit != nil, m.inflight)
	}
	if c := m.enterNote(); c != nil {
		_ = c
	}
	m.edit.input.SetValue("進捗を一段落")
	press(m, "enter")
	if m.edit != nil {
		t.Error("the note's apply must close the overlay even when the write is queued behind another")
	}
	if got := strings.Count(m.b.Task("t-9sa6").Body, "進捗を一段落"); got != 1 {
		t.Errorf("the paragraph was appended %d times, want once", got)
	}
	if !strings.Contains(m.status, "note appended") {
		t.Errorf("status = %q", m.status)
	}
	drainPersists(m, t)
}

func TestEditDueRefusesGarbageAndAcceptsForms(t *testing.T) {
	m := editModel(t, "t-9sa6")
	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	if m.edit.stage != stageInput {
		t.Fatal("due must open the text input")
	}
	m.edit.input.SetValue("someday")
	press(m, "enter")
	// t-9sa6 carries a fixture due: the refusal must keep it, not clear it.
	if before := memstore.New().Board().Task("t-9sa6").Due; !m.b.Task("t-9sa6").Due.Equal(before) {
		t.Error("garbage due must refuse and keep the existing promise")
	}
	if !m.statusErr {
		t.Error("the refusal must be surfaced in the status line")
	}

	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	m.edit.input.SetValue("2026-09-01")
	press(m, "enter")
	if got := m.b.Task("t-9sa6").Due.In(board.Zone()).Format("2006-01-02"); got != "2026-09-01" {
		t.Errorf("due = %s, want 2026-09-01", got)
	}
	drainPersists(m, t)

	// Empty input clears — once the rule is gone. t-9sa6 repeats, and a
	// repeating task keeps its due (furrow's exit 2, mirrored by SetFields):
	// the empty ⏎ is refused with the promise intact, the repeat row drops
	// the rule, and only then does the empty due clear.
	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	m.edit.input.SetValue("")
	press(m, "enter")
	if m.b.Task("t-9sa6").Due.IsZero() || !m.statusErr || !strings.Contains(m.status, "must keep a due") {
		t.Fatalf("clearing the due under a rule must be refused with the due kept: status=%q", m.status)
	}
	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	m.edit.input.SetValue("")
	press(m, "enter")
	drainPersists(m, t)

	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	m.edit.input.SetValue("")
	press(m, "enter")
	if !m.b.Task("t-9sa6").Due.IsZero() {
		t.Error("an empty due must clear")
	}
	drainPersists(m, t)
}

// The menu's due row and the input it opens spell a timed due with its
// time — the row reads what the input will open on (t-4ag4) — and ⏎ on the
// seed writes nothing (t-vamc; the roadmap's direct input is asserted in
// roadmapview_test).
func TestEditDueRowShowsAndReseedsATimedDue(t *testing.T) {
	m := editModel(t, "t-9sa6")
	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	m.edit.input.SetValue("2026-09-01T10:30")
	press(m, "enter")
	drainPersists(m, t)
	want, _ := board.ParseDue("2026-09-01T10:30")
	if got := m.b.Task("t-9sa6").Due; !got.Equal(want) {
		t.Fatalf("due = %s, want %s", got, want)
	}
	if out := frame(m); !strings.Contains(out, "2026-09-01T10:30") {
		t.Errorf("the due row must show the time the promise carries:\n%s", out)
	}
	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	if got := m.edit.input.Value(); got != "2026-09-01T10:30" {
		t.Errorf("the input must open on the stored spelling, got %q", got)
	}
	press(m, "enter")
	if got := m.b.Task("t-9sa6").Due; !got.Equal(want) {
		t.Errorf("⏎ on the seed moved the due to %s", got)
	}
	assertUnchangedInput(t, m, "edit t-9sa6 · due unchanged")
}

// assertUnchangedInput is the state after ⏎ on an input's seed: nothing in
// the write queue, and the status row saying so.
func assertUnchangedInput(t *testing.T, m *Model, note string) {
	t.Helper()
	if m.inflight || len(m.pending) > 0 {
		t.Error("⏎ on the seed queued a write — it sends the loaded copy's value over whatever the store holds now")
	}
	if m.statusErr || !strings.Contains(m.status, note) {
		t.Errorf("status = %q (err %v), want %q", m.status, m.statusErr, note)
	}
}

// ⏎ on the seed of an input that edits a stored value is not a write: the
// seed is the LOADED copy's, and sending it back replaced a due and a title
// another session had stored since the load (t-vamc, measured on a copy of
// the ridge-test store). The repeat input is the exception — ⏎ on its seed
// is the re-anchor.
func TestEditInputOnItsSeedWritesNothing(t *testing.T) {
	m := editModel(t, "t-9sa6")
	title := m.b.Task("t-9sa6").Title
	m.edit.menuIdx = int(fieldTitle)
	press(m, "enter", "enter")
	if m.edit.stage != stageMenu || m.b.Task("t-9sa6").Title != title {
		t.Errorf("⏎ on the title seed must land back on the menu with the title kept (stage %d)", m.edit.stage)
	}
	assertUnchangedInput(t, m, "edit t-9sa6 · title unchanged")

	m.edit.menuIdx = int(fieldChecklist)
	press(m, "enter", "r")
	if m.edit.stage != stageInput || m.edit.inputFor != inputCheckReword {
		t.Fatalf("r must open the reword input (stage %d)", m.edit.stage)
	}
	press(m, "enter")
	// Back in the list stage, whose keys stay on the row: there ⏎ toggles.
	assertUnchangedInput(t, m, "edit t-9sa6 · checklist item unchanged — ⏎/x toggle")

	// The seed is what the INPUT holds, not the stored text: the input
	// flattens a tab or a newline and the commit trims, so a seed taken from
	// the raw value never matched and the flattened text was written back.
	if err := m.b.CheckReword("t-9sa6", 0, "  tab\there\nnext  "); err != nil {
		t.Fatal(err)
	}
	m.edit.listIdx = 0
	press(m, "r", "enter")
	assertUnchangedInput(t, m, "checklist item unchanged")
	if got := m.b.Task("t-9sa6").Checklist[0].Text; got != "  tab\there\nnext  " {
		t.Errorf("the item was rewritten to %q", got)
	}

	// The epic list opens on the loaded copy's box: ⏎ there is the same
	// write-back, and re-filed a task another session had moved.
	press(m, "esc")
	m.edit.menuIdx = int(fieldEpic)
	press(m, "enter", "enter")
	if m.edit.stage != stageMenu {
		t.Errorf("⏎ on the current box must land back on the menu (stage %d)", m.edit.stage)
	}
	assertUnchangedInput(t, m, "edit t-9sa6 · epic unchanged")

	// An unread refusal outranks the word.
	m.fail("nope")
	m.edit.menuIdx = int(fieldTitle)
	press(m, "enter", "enter")
	if !m.statusErr || !strings.Contains(m.status, "nope") {
		t.Errorf("the unchanged note took an unread refusal off the row: %q", m.status)
	}
}

// The repeat input is the exception: ⏎ on its seed is furrow's re-anchor
// (`--repeat <rule>` alone restarts the series at the current due), a write
// the user asks for by pressing it — so it is sent, loaded copy or not.
func TestRepeatInputOnItsSeedStillWrites(t *testing.T) {
	m := editModel(t, "t-9sa6")
	m.edit.menuIdx = int(fieldDue)
	press(m, "enter")
	m.edit.input.SetValue("2026-09-01")
	press(m, "enter")
	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	m.edit.input.SetValue("FREQ=WEEKLY")
	press(m, "enter")
	drainPersists(m, t)
	press(m, "enter")
	if got := m.edit.input.Value(); got != "FREQ=WEEKLY" {
		t.Fatalf("the input must open on the stored rule, got %q", got)
	}
	press(m, "enter")
	drainPersists(m, t) // fails the test when nothing was queued
}

func TestEditChecklistCursorTogglesTheSelectedItem(t *testing.T) {
	m := editModel(t, "t-9sa6") // 6 unchecked items
	m.edit.menuIdx = int(fieldChecklist)
	press(m, "enter", "down", "down") // cursor on item 2
	press(m, "x")
	cl := m.b.Task("t-9sa6").Checklist
	if !cl[2].Done || cl[0].Done {
		t.Errorf("x must toggle the SELECTED item, not the first unfinished: %+v", cl[:3])
	}
	drainPersists(m, t)

	// a appends.
	press(m, "a")
	m.edit.input.SetValue("新しい項目")
	press(m, "enter")
	cl = m.b.Task("t-9sa6").Checklist
	if cl[len(cl)-1].Text != "新しい項目" {
		t.Errorf("a must append, got %+v", cl[len(cl)-1])
	}
	drainPersists(m, t)

	// r rewords the selected item.
	m.edit.listIdx = 0
	press(m, "r")
	m.edit.input.SetValue("書き直した")
	press(m, "enter")
	if got := m.b.Task("t-9sa6").Checklist[0].Text; got != "書き直した" {
		t.Errorf("reword = %q", got)
	}
	drainPersists(m, t)

	// d deletes the selected item.
	n := len(m.b.Task("t-9sa6").Checklist)
	m.edit.listIdx = 0
	press(m, "d")
	cl = m.b.Task("t-9sa6").Checklist
	if len(cl) != n-1 || cl[0].Text == "書き直した" {
		t.Errorf("d must delete item 0: %d items, head %q", len(cl), cl[0].Text)
	}
	drainPersists(m, t)
}

func TestEditRetitleRefusesEmptyAndApplies(t *testing.T) {
	m := editModel(t, "t-9sa6")
	press(m, "enter") // menu row 0 = title
	m.edit.input.SetValue("   ")
	press(m, "enter")
	if strings.TrimSpace(m.b.Task("t-9sa6").Title) == "" {
		t.Error("an empty retitle must refuse")
	}
	press(m, "enter")
	m.edit.input.SetValue("新しいタイトル")
	press(m, "enter")
	if got := m.b.Task("t-9sa6").Title; got != "新しいタイトル" {
		t.Errorf("title = %q", got)
	}
	drainPersists(m, t)
}

func TestEditOverlayRendersInTheFrame(t *testing.T) {
	m := boardModel(t, 240, 50)
	if err := m.demoState("edit"); err != nil {
		t.Fatal(err)
	}
	out := frame(m)
	if !strings.Contains(out, "edit t-9sa6") {
		t.Error("the overlay header is missing")
	}
	if !strings.Contains(out, "⏎/x toggle · a add · d delete · r reword") {
		t.Error("the checklist stage hints are missing")
	}
	if !strings.Contains(out, "▌ [ ]") {
		t.Error("the checklist cursor is missing")
	}
}

func TestEditEscWalksBackOut(t *testing.T) {
	m := editModel(t, "t-9sa6")
	m.edit.menuIdx = int(fieldLabels)
	press(m, "enter") // list stage
	press(m, "esc")
	if m.edit.stage != stageMenu {
		t.Error("esc from a sub-editor must return to the menu")
	}
	press(m, "esc")
	if m.mode != modeNormal || m.edit != nil {
		t.Error("esc from the menu must close the overlay")
	}
}

// epicPickerModel is the shape that broke the picker: a task whose epic
// vocabulary is far taller than the terminal. The real board carries 101
// epics against a 50-row window, so every row past the fold — the footer
// included — used to be clipped away by editLayer's MaxHeight.
func epicPickerModel(t *testing.T, epics int, filed string) *Model {
	t.Helper()
	vocab := make([]board.EpicInfo, epics)
	for i := range vocab {
		vocab[i] = board.EpicInfo{ID: fmt.Sprintf("e-%04d", i), Title: fmt.Sprintf("エピック %04d", i)}
	}
	task := &board.Task{ID: "t-big", Status: "ready", Title: "the task under edit", Epic: filed}
	m := New(memstore.NewWith(board.NewBoard([]*board.Task{task}, vocab...)), Options{})
	m.w, m.h = 200, 50
	m.recompute()
	m.relayout()
	if !m.selectID("t-big", false) {
		t.Fatal("could not select t-big")
	}
	m.enterEdit()
	m.edit.menuIdx = int(fieldEpic)
	press(m, "enter")
	if m.edit.stage != stageList || m.edit.field != fieldEpic {
		t.Fatalf("stage = %d field = %d, want the epic list", m.edit.stage, m.edit.field)
	}
	return m
}

// cursorLine is the frame line carrying the list cursor. The board view draws
// no other ▌, so this is unambiguous while the overlay is up.
func cursorLine(t *testing.T, out string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "▌ ") {
			return l
		}
	}
	t.Fatalf("no list cursor in the frame:\n%s", out)
	return ""
}

func TestEditListKeepsTheFooterOnFrame(t *testing.T) {
	m := epicPickerModel(t, 101, "")
	out := frame(m)
	if !strings.Contains(out, "⏎ select · esc back") {
		t.Error("a vocabulary taller than the terminal must not push the key hints off-frame")
	}
	// The clipped tail has to SAY it is clipped, the way a clipped column does.
	if !strings.Contains(out, "below") {
		t.Errorf("the clipped tail must be announced:\n%s", out)
	}
}

func TestEditListWindowsAroundTheCursor(t *testing.T) {
	m := epicPickerModel(t, 101, "")
	press(m, strings.Split(strings.Repeat("down ", 60), " ")[:60]...)
	if m.edit.listIdx != 60 {
		t.Fatalf("listIdx = %d, want 60", m.edit.listIdx)
	}
	rows := m.editListRows(m.b.Task("t-big"))
	out := frame(m)
	if line := cursorLine(t, out); !strings.Contains(line, rows[60]) {
		t.Errorf("the cursor walked off-frame: cursor line %q, want %q", line, rows[60])
	}
	if !strings.Contains(out, "above") || !strings.Contains(out, "below") {
		t.Errorf("a window clipped at both ends must announce both:\n%s", out)
	}
	if !strings.Contains(out, "⏎ select · esc back") {
		t.Error("the key hints must survive a deep cursor")
	}

	// Selection semantics are untouched: up from row 0 still wraps to the last
	// row, and the render follows it to the tail.
	press(m, strings.Split(strings.Repeat("up ", 60), " ")[:60]...)
	press(m, "up")
	if m.edit.listIdx != len(rows)-1 {
		t.Fatalf("listIdx = %d, want a wrap to %d", m.edit.listIdx, len(rows)-1)
	}
	out = frame(m)
	if line := cursorLine(t, out); !strings.Contains(line, rows[len(rows)-1]) {
		t.Errorf("the wrapped cursor is off-frame: cursor line %q", line)
	}
	if !strings.Contains(out, "⏎ select · esc back") {
		t.Error("the key hints must survive the wrap to the tail")
	}
}

func TestEditEpicOpensOnTheCurrentEpic(t *testing.T) {
	// Row 0 is "(unfiled)", whose Enter PERSISTS `furrow set --clear-epic`. A filed
	// task must never open there.
	m := epicPickerModel(t, 101, "e-0042")
	if got := m.edit.listIdx; got != 43 {
		t.Errorf("listIdx = %d, want 43 (row 0 is (unfiled), so e-0042 is row 43)", got)
	}
	rows := m.editListRows(m.b.Task("t-big"))
	if line := cursorLine(t, frame(m)); !strings.Contains(line, rows[43]) {
		t.Errorf("the opening cursor is off-frame: cursor line %q", line)
	}

	// Unfiled still opens on "(unfiled)".
	m2 := epicPickerModel(t, 101, "")
	if got := m2.edit.listIdx; got != 0 {
		t.Errorf("unfiled listIdx = %d, want 0", got)
	}

	// An id the board cannot resolve falls back to row 0 rather than to a
	// wrong epic.
	m3 := epicPickerModel(t, 101, "e-gone")
	if got := m3.edit.listIdx; got != 0 {
		t.Errorf("stale membership listIdx = %d, want 0", got)
	}
}

func TestEditDepsRemovesAndAddsEdges(t *testing.T) {
	m := editModel(t, "t-jv3j") // waits on t-ehk7 (open) and t-t38k (done)
	m.edit.menuIdx = int(fieldDeps)
	press(m, "enter") // into the deps list
	if m.edit.stage != stageList || m.edit.field != fieldDeps {
		t.Fatalf("the deps sub-editor did not open: stage=%d field=%d", m.edit.stage, m.edit.field)
	}

	// ⏎ on a row removes the edge — deps have no re-add toggle.
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-jv3j").Deps, ","); got != "t-t38k" {
		t.Errorf("deps = %q, want t-t38k (t-ehk7 removed)", got)
	}
	drainPersists(m, t)

	// a + a task id re-adds it, and the rebuilt graph blocks on it again.
	press(m, "a")
	m.edit.input.SetValue("t-ehk7")
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-jv3j").Deps, ","); got != "t-t38k,t-ehk7" {
		t.Errorf("deps = %q, want t-t38k,t-ehk7", got)
	}
	if got := m.g.BlockedBy("t-jv3j"); len(got) != 1 || got[0] != "t-ehk7" {
		t.Errorf("the graph must be recomputed after the add: BlockedBy = %v", got)
	}
	// The apply lands back in the LIST, where ⏎ removes — the input's
	// "⏎ apply" note surviving past the add made the very next ⏎ silently
	// delete the dep under the cursor.
	if strings.Contains(m.status, "⏎ apply") {
		t.Errorf("the status still advertises the input's keys after the add: %q", m.status)
	}
	drainPersists(m, t)

	// Removing the LAST row must pull the cursor back inside the list — a
	// cursor parked one past the end makes the next ⏎ an invisible no-op.
	m.edit.listIdx = 1 // t-ehk7, the re-added tail
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-jv3j").Deps, ","); got != "t-t38k" {
		t.Errorf("deps = %q, want t-t38k", got)
	}
	if m.edit.listIdx != 0 {
		t.Errorf("listIdx = %d after removing the last row, want 0", m.edit.listIdx)
	}
	drainPersists(m, t)
}

// A dep whose target is gone (archived, say) still renders — as the ? row —
// and its removal must go through: real furrow accepts `set --rm-dep` on a
// dangling edge, so a store adapter that validates the DEP id refuses the one
// removal that matters and rolls the board back.
func TestEditDepsRemovesADanglingDep(t *testing.T) {
	b := board.NewBoard([]*board.Task{
		{ID: "t-aaa", Title: "生きている方", Status: "backlog", Priority: 10, Deps: []string{"t-ghost"}},
	})
	m := New(memstore.NewWith(b), Options{})
	m.w, m.h = 240, 50
	m.recompute()
	m.relayout()
	if !m.selectID("t-aaa", false) {
		t.Fatal("could not select t-aaa")
	}
	m.enterEdit()
	m.edit.menuIdx = int(fieldDeps)
	press(m, "enter")

	if frame := ansiStrip(m.View().Content); !strings.Contains(frame, "? t-ghost") {
		t.Error("the dangling dep must render as the ? row")
	}

	press(m, "enter") // remove the edge
	if got := m.b.Task("t-aaa").Deps; len(got) != 0 {
		t.Fatalf("the dangling edge survived: %v", got)
	}
	drainPersists(m, t)
	if m.statusErr {
		t.Errorf("removing a dangling dep must persist cleanly, got %q", m.status)
	}
}

func TestEditDepsRefusesWhatFurrowWould(t *testing.T) {
	m := editModel(t, "t-jv3j")
	m.edit.menuIdx = int(fieldDeps)
	press(m, "enter")

	// An id not on the board: refused locally, nothing queued.
	press(m, "a")
	m.edit.input.SetValue("t-nope")
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-jv3j").Deps, ","); got != "t-ehk7,t-t38k" {
		t.Errorf("a refused add must leave deps untouched: %q", got)
	}
	if !m.statusErr {
		t.Error("the refusal must land on the status row")
	}
	if m.inflight || len(m.pending) > 0 {
		t.Error("a locally refused add must not reach the persist queue")
	}

	// A cycle: t-pk4f already waits on t-jv3j, so t-jv3j → t-pk4f closes it.
	press(m, "a")
	m.edit.input.SetValue("t-pk4f")
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-jv3j").Deps, ","); got != "t-ehk7,t-t38k" {
		t.Errorf("a cycle-closing add must refuse: %q", got)
	}
	if m.inflight || len(m.pending) > 0 {
		t.Error("a cycle-closing add must not reach the persist queue")
	}
}

func TestEditRefsRemovesAndAdds(t *testing.T) {
	m := editModel(t, "t-9sa6") // carries a file:line and a URL, in that order
	m.edit.menuIdx = int(fieldRefs)
	press(m, "enter")
	if m.edit.stage != stageList || m.edit.field != fieldRefs {
		t.Fatalf("the refs sub-editor did not open: stage=%d field=%d", m.edit.stage, m.edit.field)
	}

	// ⏎ on a row removes it — refs have no re-add toggle.
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-9sa6").Refs, ","); got != "https://camp.example.com/loading-guide" {
		t.Errorf("refs = %q, want the URL alone (the file:line removed)", got)
	}
	drainPersists(m, t)

	// a + free text appends AT THE END — refs are a sequence, and an add that
	// sorted itself before the URL would lie about furrow's order.
	press(m, "a")
	m.edit.input.SetValue("internal/ui/peek.go:54")
	press(m, "enter")
	if got := strings.Join(m.b.Task("t-9sa6").Refs, ","); got != "https://camp.example.com/loading-guide,internal/ui/peek.go:54" {
		t.Errorf("refs = %q, want the add appended after the URL", got)
	}
	drainPersists(m, t)

	// Removing the LAST row must pull the cursor back inside the list, like
	// the deps list — a cursor one past the end makes the next ⏎ a no-op.
	m.edit.listIdx = 1
	press(m, "enter")
	if m.edit.listIdx != 0 {
		t.Errorf("listIdx = %d after removing the last row, want 0", m.edit.listIdx)
	}
	drainPersists(m, t)
}

func TestEditRefsRenderInPeekAndMenu(t *testing.T) {
	m := boardModel(t, 240, 50)
	if err := m.demoState("refs"); err != nil {
		t.Fatal(err)
	}
	out := frame(m)
	// The section header counts, and both documented forms render.
	if !strings.Contains(out, "refs 2") {
		t.Error("the peek's refs section is missing")
	}
	if !strings.Contains(out, "docs/積載図-2026.md:18") || !strings.Contains(out, "https://camp.example.com/loading-guide") {
		t.Error("the refs rows are missing from the peek")
	}
	// The MENU half: its refs row joins the values on a middle dot — a form
	// the peek (one ref per line) never renders, so this bites on the menu
	// row alone. Not a comma: a ref may carry one since furrow #317, so a
	// comma-joined row would read as a split.
	m.enterEdit()
	if got := frame(m); !strings.Contains(got, "docs/積載図-2026.md:18 · http") {
		t.Error("the edit menu's refs row is missing its dot-joined value")
	}
}

func TestNoteAppendsAndPersists(t *testing.T) {
	m := boardModel(t, 240, 50)
	if !m.selectID("t-9sa6", false) {
		t.Fatal("could not select t-9sa6")
	}
	before := m.b.Task("t-9sa6").Body

	press(m, "n")
	if m.mode != modeEdit || m.edit == nil || m.edit.stage != stageInput || m.edit.inputFor != inputNote {
		t.Fatal("n must open the note input directly")
	}
	if !m.peekOpen {
		t.Error("the peek must open with the note input, so the append is visible landing")
	}
	m.edit.input.SetValue("重量実測まで完了。次はレイアウト案。")
	press(m, "enter")

	if m.mode != modeNormal || m.edit != nil {
		t.Error("a landed note must close the overlay — one paragraph per open")
	}
	want := before + "\n\n重量実測まで完了。次はレイアウト案。\n" // fixture body has no trailing newline
	if got := m.b.Task("t-9sa6").Body; got != want {
		t.Errorf("body = %q, want the appended paragraph %q", got, want)
	}
	drainPersists(m, t)
}

// The rollback window: a note ⏎ while the board is showing a refused write
// must apply NOTHING — applyCheck would land the paragraph locally, the queue
// would drop the write, and the re-focused input would invite a retry that
// stacks unsaved copies (found by review).
func TestNoteRefusesDuringRollback(t *testing.T) {
	m := boardModel(t, 240, 50)
	if !m.selectID("t-9sa6", false) {
		t.Fatal("could not select t-9sa6")
	}
	before := m.b.Task("t-9sa6").Body
	press(m, "n")
	m.edit.input.SetValue("巻き戻し中の幽霊段落")
	m.rollingBack = true
	press(m, "enter", "enter") // an impatient retry must not stack either
	if got := m.b.Task("t-9sa6").Body; got != before {
		t.Errorf("the note landed on a rolling-back board: %q", got)
	}
	if m.inflight || len(m.pending) > 0 {
		t.Error("nothing must reach the persist queue in the rollback window")
	}
	if !m.statusErr {
		t.Error("the refusal must land on the status row")
	}
	if m.edit == nil || m.edit.input.Value() == "" {
		t.Error("the typed text must survive the refusal — the input stays open")
	}
}

func TestNoteEscAndEmptySubmitAppendNothing(t *testing.T) {
	m := boardModel(t, 240, 50)
	if !m.selectID("t-9sa6", false) {
		t.Fatal("could not select t-9sa6")
	}
	before := m.b.Task("t-9sa6").Body

	press(m, "n")
	m.edit.input.SetValue("捨てられる下書き")
	press(m, "esc")
	if m.mode != modeNormal || m.edit != nil {
		t.Error("esc must close the note input entirely — there is no menu behind it")
	}

	press(m, "n")
	press(m, "enter") // empty submit backs out, never furrow's empty-text refusal
	if m.mode != modeNormal || m.edit != nil {
		t.Error("an empty ⏎ must close the note input")
	}
	if m.statusErr {
		t.Errorf("an empty back-out is not an error: %q", m.status)
	}

	if got := m.b.Task("t-9sa6").Body; got != before {
		t.Errorf("body changed without an apply: %q", got)
	}
	if m.inflight || len(m.pending) > 0 {
		t.Error("nothing must reach the persist queue")
	}
}

// furrow permits a task to stay filed under a CLOSED box — it lints that
// epic-closed, a warning, not an error — and the --all read makes such a
// membership resolve like any other. Both halves of that are traps:
//
//   - the menu would render the closed box's title with nothing to distinguish
//     it, so the one fact worth noticing is the one not shown;
//   - the picker is INDEXED, and a current value it cannot represent lands the
//     cursor on row 0, "(unfiled)", whose ⏎ persists `set --clear-epic`.
//
// The second one is a silent unfile one keystroke from the cursor's resting
// place, which is the trap the landing rule exists to prevent in the first
// place.
func TestAClosedMembershipIsRepresentableInTheEpicPicker(t *testing.T) {
	task := &board.Task{ID: "t-filed", Title: "閉じた箱の中の一枚", Status: "backlog",
		Priority: 10, Epic: "e-shut"}
	b := board.NewBoard([]*board.Task{task},
		board.EpicInfo{ID: "e-open", Title: "開いている箱"},
		board.EpicInfo{ID: "e-shut", Title: "閉じた箱",
			Lane: board.FixtureEpicLane("achieved"), ClosedAt: time.Date(2026, 7, 15, 9, 12, 7, 0, time.UTC)},
	)
	m := New(memstore.NewWith(b), Options{})
	m.w, m.h = 240, 50
	m.recompute()
	m.relayout()

	if !m.selectID("t-filed", false) {
		t.Fatal("t-filed is not on the board")
	}
	m.enterEdit()
	if m.edit == nil {
		t.Fatal("the edit overlay did not open")
	}
	m.edit.menuIdx = int(fieldEpic)
	press(m, "enter") // the picker, with its landing rule applied

	rows := m.editListRows(task)
	if len(rows) != 3 {
		t.Fatalf("picker rows = %v, want (unfiled) + the open box + the task's own closed box", rows)
	}
	if !strings.Contains(rows[2], "e-shut") || !strings.Contains(rows[2], "(closed)") {
		t.Errorf("the closed row = %q, want it named AND marked closed", rows[2])
	}
	if m.edit.listIdx != 2 {
		t.Errorf("cursor landed on row %d (%q) — it must open on the task's own box, "+
			"never on (unfiled), whose ⏎ unfiles the task", m.edit.listIdx, rows[m.edit.listIdx])
	}

	// And the menu label says so, which is the signal the raw id used to give
	// before a closed box resolved.
	if out := frame(m); !strings.Contains(out, "閉じた箱 (closed)") {
		t.Error("the epic row must mark a membership furrow itself lints (epic-closed)")
	}
}

// The repeat row (t-zbmv) is `furrow set --repeat` / `--clear-repeat`: the
// input opens seeded with the stored rule, a spelling lands as typed with the
// series anchored at the due (the compiled form arrives with the re-read),
// and an empty ⏎ drops the rule and keeps the due.
func TestEditRepeatMirrorsSetRepeat(t *testing.T) {
	m := editModel(t, "t-9sa6") // the fixture's weekly task: a due and FREQ=WEEKLY
	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	if m.edit.stage != stageInput {
		t.Fatal("repeat must open the text input")
	}
	if got := m.edit.input.Value(); got != "FREQ=WEEKLY" {
		t.Errorf("the input is seeded with %q, want the stored rule FREQ=WEEKLY", got)
	}
	m.edit.input.SetValue("every 2 weeks on mon,thu")
	press(m, "enter")
	x := m.b.Task("t-9sa6")
	if x.Repeat != "every 2 weeks on mon,thu" || !x.RepeatAnchor.Equal(x.Due) {
		t.Errorf("repeat=%q anchor=%v, want the spelling as typed anchored at the due %v", x.Repeat, x.RepeatAnchor, x.Due)
	}
	if m.edit.stage != stageMenu || m.statusErr {
		t.Errorf("stage=%d statusErr=%v, want back on the menu with no refusal", m.edit.stage, m.statusErr)
	}
	drainPersists(m, t)

	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	m.edit.input.SetValue("")
	press(m, "enter")
	if x.Repeat != "" || !x.RepeatAnchor.IsZero() || x.Due.IsZero() {
		t.Errorf("an empty ⏎ must drop the rule and keep the due: %+v", x)
	}
	drainPersists(m, t)
}

// A task with no due cannot carry a rule (furrow's exit 2): the row states
// it before the press and the press is refused on the menu, queuing nothing.
func TestEditRepeatRefusesATaskWithNoDue(t *testing.T) {
	m := boardModel(t, 240, 50)
	id := ""
	for _, x := range m.b.Tasks() {
		if x.Due.IsZero() && x.Repeat == "" && x.Closed.IsZero() && m.selectID(x.ID, false) {
			id = x.ID
			break
		}
	}
	if id == "" {
		t.Fatal("the fixture has no selectable open task without a due")
	}
	m.enterEdit()
	if m.edit == nil {
		t.Fatal("enterEdit did not open the overlay")
	}
	if out := frame(m); !strings.Contains(out, "needs a due first") {
		t.Errorf("the repeat row must state its precondition before the press:\n%s", out)
	}
	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	if m.edit.stage != stageMenu || !m.statusErr || !strings.Contains(m.status, "set due first") {
		t.Errorf("stage=%d statusErr=%v status=%q, want the press refused on the menu", m.edit.stage, m.statusErr, m.status)
	}
	if m.inflight || len(m.pending) > 0 {
		t.Error("a refused press must queue nothing")
	}
	if m.b.Task(id).Repeat != "" {
		t.Error("a refused press must write nothing")
	}
}

// A closed task cannot take a rule either (furrow's exit 2, judged after the
// due): the row states it and the press is refused, while a closed task
// with no due is answered with the due, as furrow does.
func TestEditRepeatRefusesAClosedTask(t *testing.T) {
	closedAt := time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC)
	b := board.NewBoard([]*board.Task{
		{ID: "c", Status: "done", Title: "closed with due", Priority: 10, Due: closedAt.Add(48 * time.Hour), Closed: closedAt},
		{ID: "cn", Status: "done", Title: "closed no due", Priority: 20, Closed: closedAt},
	})
	m := New(memstore.NewWith(b), Options{})
	m.w, m.h = 240, 50
	m.recompute()
	m.relayout()
	for _, tc := range []struct{ id, cell, reason string }{
		{"c", "— closed; reopen it first", "reopen it first"},
		{"cn", "— needs a due first", "set due first"},
	} {
		if !m.selectID(tc.id, false) {
			t.Fatalf("could not select %s", tc.id)
		}
		m.enterEdit()
		if m.edit == nil {
			t.Fatal("enterEdit did not open the overlay")
		}
		if out := frame(m); !strings.Contains(out, tc.cell) {
			t.Errorf("%s: the repeat row must read %q before the press:\n%s", tc.id, tc.cell, out)
		}
		m.edit.menuIdx = int(fieldRepeat)
		press(m, "enter")
		if m.edit.stage != stageMenu || !m.statusErr || !strings.Contains(m.status, tc.reason) {
			t.Errorf("%s: stage=%d statusErr=%v status=%q, want the press refused on the menu naming %q", tc.id, m.edit.stage, m.statusErr, m.status, tc.reason)
		}
		if m.inflight || len(m.pending) > 0 || m.b.Task(tc.id).Repeat != "" {
			t.Errorf("%s: a refused press must write and queue nothing", tc.id)
		}
		press(m, "esc")
	}
}

// A closed task that somehow carries a rule (no furrow write produces one)
// still shows it and opens the input, so the drop — furrow's exit 0 —
// stays reachable; only a non-empty rule is refused there.
func TestEditRepeatOnAClosedTaskWithARuleStaysClearable(t *testing.T) {
	closedAt := time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC)
	b := board.NewBoard([]*board.Task{
		{ID: "c", Status: "done", Title: "closed with rule", Priority: 10, Due: closedAt.Add(48 * time.Hour), Closed: closedAt, Repeat: "FREQ=WEEKLY", RepeatAnchor: closedAt},
	})
	m := New(memstore.NewWith(b), Options{})
	m.w, m.h = 240, 50
	m.recompute()
	m.relayout()
	if !m.selectID("c", false) {
		t.Fatal("could not select c")
	}
	m.enterEdit()
	if out := frame(m); !strings.Contains(out, "FREQ=WEEKLY") || strings.Contains(out, "reopen it first") {
		t.Errorf("the row must show the rule, not the closed precondition:\n%s", out)
	}
	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	if m.edit.stage != stageInput {
		t.Fatal("the input must open so the rule can be dropped")
	}
	m.edit.input.SetValue("daily")
	press(m, "enter")
	if !m.statusErr || m.b.Task("c").Repeat != "FREQ=WEEKLY" {
		t.Errorf("a new rule on a closed task must be refused with the old one kept: status=%q repeat=%q", m.status, m.b.Task("c").Repeat)
	}
	m.edit.menuIdx = int(fieldRepeat)
	press(m, "enter")
	m.edit.input.SetValue("")
	press(m, "enter")
	if m.b.Task("c").Repeat != "" || m.statusErr {
		t.Errorf("an empty ⏎ must drop the rule on a closed task: status=%q", m.status)
	}
	drainPersists(m, t)
}
