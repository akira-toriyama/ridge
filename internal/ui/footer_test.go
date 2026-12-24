package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/akira-toriyama/ridge/internal/board"
	"github.com/akira-toriyama/ridge/internal/store/memstore"
)

// dumpFrame renders one plain frame in the given transient state.
func dumpFrame(t *testing.T, w, h int, demo string) []string {
	t.Helper()
	m := New(memstore.New(), Options{})
	out, err := m.Dump(w, h, demo, true)
	if err != nil {
		t.Fatalf("dump %q: %v", demo, err)
	}
	return strings.Split(out, "\n")
}

// The frame carries no key list anywhere except the `?` overlay. A partial one
// is worse than none: the old footer listed `>` and not `<`, and a reader took
// that for the whole surface and concluded the jump was one-way.
//
// The fingerprint is bubbles' ShortHelpView separator, " • ", counted PER LINE.
//
// Two weaker fingerprints were tried and both were wrong, in opposite
// directions. A bare Contains(" • ") is too loose: task bodies are markdown and
// the fixture has bulleted lists, so the peek renders single bullets as
// content. A list of WithHelp texts was far too tight — of the four strings it
// used, only "jump to blocker" was ever printed by a footer at all, so the
// move, edit and graph subtests passed with all four footers present.
//
// Two or more separators on ONE line is the discriminator: every deleted footer
// listed at least six bindings, and no markdown line in the fixture carries two
// bullets.
func TestNoKeyListOutsideTheHelpOverlay(t *testing.T) {
	// Driven off DemoNames, not a hand-copied list: a hardcoded copy once
	// quietly exempted `filter` and `fail` from this invariant. ""
	// is the plain board, which has no demo name.
	demos := append([]string{""}, DemoNames...)
	for _, demo := range demos {
		if demo == "help" {
			continue // the help overlay is the one place a key list belongs
		}
		name := demo
		if name == "" {
			name = "board"
		}
		t.Run(name, func(t *testing.T) {
			for _, line := range dumpFrame(t, 240, 50, demo) {
				if strings.Count(line, " • ") >= 2 {
					t.Errorf("key list leaked into the frame: %q", strings.TrimSpace(line))
				}
			}
		})
	}

	t.Run("help overlay still lists them", func(t *testing.T) {
		frame := strings.Join(dumpFrame(t, 240, 50, "help"), "\n")
		for _, want := range []string{"jump to blocker", "jump back", "dep graph", "slice panel"} {
			if !strings.Contains(frame, want) {
				t.Errorf("? overlay lost %q — it is the only place the keys are listed now", want)
			}
		}
	})
}

// Every view that prints `? help` must actually draw the overlay when `?` is
// pressed. The graph did not: it composes its frame as a string rather than
// through the compositor, so `?` set the flag and changed nothing on screen —
// which is the exact failure the footers were deleted for, one layer up.
func TestHelpOverlayOpensInEveryViewThatAdvertisesIt(t *testing.T) {
	for _, tc := range []struct{ name, demo string }{
		{"board", ""},
		{"table", "sort"},
		{"graph", "graph"},
		{"map", "map"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(memstore.New(), Options{})
			if _, err := m.Dump(240, 50, tc.demo, true); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(m.frameRows(t, 240, 50), "\n"), "? help") {
				t.Fatal("setup: this view does not advertise ? help")
			}
			m.Update(keyMsg("?"))
			if !m.fullHelp {
				t.Fatal("? did not set fullHelp")
			}
			frame := strings.Join(m.frameRows(t, 240, 50), "\n")
			if !strings.Contains(frame, "jump to blocker") {
				t.Error("? is advertised here but the overlay is never drawn")
			}
		})
	}
}

// frameRows renders the model as it currently stands, without resetting state.
func (m *Model) frameRows(t *testing.T, w, h int) []string {
	t.Helper()
	m.w, m.h = w, h
	m.help.SetWidth(w)
	m.recompute()
	m.relayout()
	var s string
	switch m.view {
	case viewTable:
		s = m.renderTable()
	case viewGraph:
		s = m.renderGraph()
	case viewMap:
		s = m.renderMap()
	case viewBoxes:
		s = m.renderBoxes()
	default:
		s = m.renderBoard()
	}
	return strings.Split(ansi.Strip(s), "\n")
}

// A live store behind the schema gate keeps its read-only warning in the
// opening frame. newModel sets that warning once and nothing ever restores it,
// so whatever the constructor writes over it is gone for the whole session —
// and the startup note added here first overwrote it with "fixture · N tasks",
// which is worse than a lost warning: "fixture" is the one word that means
// nothing you do touches disk.
func TestReadOnlyBoardKeepsItsWarningInTheOpeningFrame(t *testing.T) {
	ro := memstore.New().Board()
	gated := board.NewStoreBoard(ro.Lanes(), ro.Tasks(), ro.EpicRules(), ro.EpicsAll(), false, "board-behind")
	p := newScriptedProvider(func() *board.Board { return gated }) // Live() is true

	m := New(p, Options{})
	if !strings.Contains(m.status, "read-only") {
		t.Errorf("status = %q, want the read-only warning", m.status)
	}
	if !m.statusErr {
		t.Error("the read-only warning lost its error styling")
	}
	if strings.Contains(m.status, "fixture") {
		t.Errorf("a live gated store was labelled a fixture: %q", m.status)
	}

	out, err := m.Dump(240, 50, "", true)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "read-only") {
		t.Errorf("last row = %q, want the read-only warning", strings.TrimSpace(last))
	}
}

// The last row is the status line, and it is reserved even when there is
// nothing to say, so a message appearing never shifts the board under the
// cursor.
func TestLastRowIsTheStatusLine(t *testing.T) {
	lines := dumpFrame(t, 240, 50, "")
	if len(lines) != 50 {
		t.Fatalf("frame is %d rows, want 50", len(lines))
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if last != "fixture · 36 tasks" {
		t.Errorf("last row = %q, want the startup status line", last)
	}

	// And with the status cleared it is blank rather than absent.
	m := New(memstore.New(), Options{})
	m.status = ""
	out, err := m.Dump(240, 50, "", true)
	if err != nil {
		t.Fatal(err)
	}
	blank := strings.Split(out, "\n")
	if len(blank) != 50 {
		t.Fatalf("frame with an empty status is %d rows, want 50", len(blank))
	}
	if strings.TrimSpace(blank[len(blank)-1]) != "" {
		t.Errorf("last row = %q, want blank", blank[len(blank)-1])
	}
	// The board must not have grown into the reserved row.
	if blank[boardTop] != lines[boardTop] {
		t.Error("clearing the status moved the board")
	}
}

// `? help` is the whole in-app pointer to the key surface, so it must be on
// screen in every view and never scroll away.
func TestTitleRowPointsAtTheHelpOverlay(t *testing.T) {
	for _, demo := range []string{"", "graph", "map", "slice", "sort"} {
		name := demo
		if name == "" {
			name = "board"
		}
		t.Run(name, func(t *testing.T) {
			lines := dumpFrame(t, 240, 50, demo)
			if !strings.Contains(lines[rowTitle], "? help") {
				t.Errorf("title row lost the help pointer: %q", strings.TrimSpace(lines[rowTitle]))
			}
		})
	}
}

// The read-only warning survives to the frame at every width this board is
// read at, and it is the ⚠ row rather than a quiet note. Reaching this state
// for real needs a store on an older schema, so `-readonly` (memstore.NewGated)
// is the only way a human ever sees it — this pins that the route works.
func TestGatedBoardRendersItsWarningAtEveryWidth(t *testing.T) {
	for _, w := range []int{240, 320, 400} {
		gated := memstore.NewGated("board-behind")
		m := New(gated, Options{})
		out, err := m.Dump(w, 50, "", true)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(out, "\n")
		last := strings.TrimSpace(lines[len(lines)-1])
		if !strings.Contains(last, "read-only") || !strings.Contains(last, "board-behind") {
			t.Errorf("w=%d last row = %q, want the read-only warning naming the schema state", w, last)
		}
		if !strings.HasPrefix(last, "⚠") {
			t.Errorf("w=%d last row = %q, want the ⚠ error row", w, last)
		}
	}
}

// Every -demo name in ui.DemoNames must render AND must actually change the
// frame. An err==nil check alone passed with both new demo bodies deleted:
// demoState returns nil for any name it has a case for, empty or not.
func TestEveryAdvertisedDemoRenders(t *testing.T) {
	plain := strings.Join(dumpFrame(t, 240, 50, ""), "\n")
	for _, d := range DemoNames {
		m := New(memstore.New(), Options{})
		out, err := m.Dump(240, 50, d, true)
		if err != nil {
			t.Errorf("-demo %s: %v", d, err)
			continue
		}
		if out == plain {
			t.Errorf("-demo %s renders the same frame as no demo at all — the case is empty", d)
		}
	}
	m := New(memstore.New(), Options{})
	if _, err := m.Dump(240, 50, "nope", true); err == nil {
		t.Error("an unknown -demo must be an error, not a silent board")
	}
}

// The gated fixture REFUSES writes, the way a real schema-gated store does.
// Gating only Board.Writable() left every persist succeeding, so `-mock
// -readonly` said "writes will fail" and then let them all through — measured
// against a real store on an older schema, where every set/done/add exits 2.
func TestGatedBoardRollsBackAWrite(t *testing.T) {
	m := New(memstore.NewGated("board-behind"), Options{})
	m.w, m.h = 240, 50
	m.recompute()
	m.relayout()

	moved, cmd, err := m.commitMove("t-ehk7", "backlog", "ready", 0)
	if err != nil || !moved || cmd == nil {
		t.Fatalf("setup: moved=%v cmd=%v err=%v", moved, cmd != nil, err)
	}
	msg, ok := cmd().(persistDoneMsg)
	if !ok {
		t.Fatal("setup: the move did not produce a persist result")
	}
	if msg.err == nil {
		t.Fatal("a gated store accepted a move — the read-only board is not read-only")
	}
	m.onPersistDone(msg)
	if !m.rollingBack {
		t.Error("a refused write did not open the rollback window")
	}
	if !m.statusErr {
		t.Error("a refused write did not surface as an error row")
	}
}

// A task whose status names no lane is in Tasks() and in no column, so the
// load note's count must name the gap: "fixture · 3 tasks" over a board that
// draws one is the honesty failure this pins — and the title bar's count is
// the lanes', not Tasks(), or the same board reads "1/3 tasks" as if a filter
// were on. Two such tasks, so the COUNT is pinned and not merely "some".
// Built off the fixture, which has no such task (and must not grow one: it
// breaks 21 tests).
func TestTheLoadNoteNamesTasksThatNoLaneHolds(t *testing.T) {
	b := board.NewBoard([]*board.Task{
		{ID: "a", Title: "on the board", Status: "ready", Priority: 10},
		{ID: "x", Title: "lane removed from config", Status: "archived", Priority: 10},
		{ID: "y", Title: "lane renamed in config", Status: "someday", Priority: 20},
	})
	m := New(memstore.NewWith(b), Options{})
	held := 0
	for _, l := range m.b.Lanes() {
		held += len(m.b.LaneTasks(l.Name))
	}
	if held != 1 {
		t.Fatalf("setup: the lanes hold %d tasks, want 1", held)
	}
	got := ansiStrip(m.status)
	if !strings.Contains(got, "3 tasks") || !strings.Contains(got, "2 in no lane") {
		t.Errorf("the load note is %q — it must count 3 and say 2 are in no lane", got)
	}
	m.w, m.h = 240, 40
	m.relayout()
	if out := frame(m); strings.Contains(out, "1/3 tasks") || !strings.Contains(out, "1 tasks") {
		t.Errorf("the title bar counts Tasks() rather than the lanes:\n%s", out)
	}
	// And the ordinary case stays clean: no gap, no clause.
	if s := boardModel(t, 240, 40).status; strings.Contains(s, "in no lane") {
		t.Errorf("a board whose lanes hold every task says %q", s)
	}
}

// The state above must be producible headless in one frame (CLAUDE.md), and
// the fixture cannot carry it, so the demo builds it onto the fixture.
func TestTheUnlanedDemoShowsTheClause(t *testing.T) {
	m := New(memstore.New(), Options{})
	out, err := m.Dump(240, 40, "unlaned", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1 in no lane") {
		t.Errorf("-demo unlaned draws no load-note clause:\n%s", out)
	}
	if !strings.Contains(out, "36 tasks") {
		t.Errorf("-demo unlaned: the title bar should count the 36 laned tasks, not 37:\n%s", out)
	}
}
