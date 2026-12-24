package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	lg "charm.land/lipgloss/v2"

	"github.com/akira-toriyama/ridge/internal/board"
	"github.com/akira-toriyama/ridge/internal/store/memstore"
)

// allDepStatesBoard carries one box whose deps cover all six states at once —
// open, open-and-stuck, open-but-unresolvable, closed, missing, satisfied. No
// board furrow produces holds the last one (epicfacts.go says why), and the
// fixture reaches only three of the six across its four dep edges, so the
// states are built rather than found.
func allDepStatesBoard(t *testing.T, w int) *Model {
	t.Helper()
	b := board.NewBoard(
		[]*board.Task{{ID: "t-solo", Title: "箱の中の一枚", Status: "backlog", Priority: 10, Epic: "e-wait"}},
		board.EpicInfo{
			ID: "e-wait", Title: "待つ箱", Done: 2, Total: 9,
			Lane: board.FixtureEpicLane("active"), Stuck: true,
			MemberRepos: []string{"tomo/a", "tomo/b"}, Labels: []string{"refactor", "bug"},
			Meta:     map[string]string{"k2": "v", "k1": "v"},
			Deps:     []string{"e-open", "e-stuck", "e-ghost", "e-closed", "e-miss", "e-sat"},
			OpenDeps: []string{"e-open", "e-stuck", "e-ghost"},
		},
		board.EpicInfo{ID: "e-open", Title: "開いている箱", Done: 1, Total: 5},
		board.EpicInfo{ID: "e-stuck", Title: "詰まった箱", Done: 1, Total: 4, Stuck: true},
		board.EpicInfo{ID: "e-closed", Title: "閉じた箱", Done: 3, Total: 3,
			Lane: board.FixtureEpicLane("achieved"), ClosedAt: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)},
		board.EpicInfo{ID: "e-sat", Title: "満了した箱", Done: 2, Total: 6},
	)
	m := New(memstore.NewWith(b), Options{})
	m.Update(tea.WindowSizeMsg{Width: w, Height: 50})
	return m
}

// The three surfaces that state an epic's dep edges, over every state at once.
// They share one classifier and deliberately do NOT share their wording: the
// glyph prefix, the STUCK marker and whether a satisfied dep shows its numbers
// are per-surface choices. Written out in full because the invariant was held
// by prose alone before — three comments forbidding a second vocabulary, over
// three ladders that had already drifted to six, five and four branches.
//
// bite-exempt: it pins behaviour that already existed. All three ladders
// rendered exactly this before they were re-expressed over epicDepStateOf;
// measured, 80 surface renders across six states and ten chip sets are
// byte-identical across the change.
func TestTheThreeEpicDepLaddersAgreeWhereTheyMustAndDifferWhereTheyShould(t *testing.T) {
	for _, tc := range []struct {
		surface string
		open    func(*Model)
		want    []string
		// want alone cannot separate the two unresolvable states: "e-ghost" is
		// a prefix of "e-ghost (missing)", so a surface that labelled an OPEN
		// unresolvable dep as missing passed (found in review of #120). These
		// are the collapses each surface must not make.
		notWant []string
	}{
		{
			// The peek is the only surface that marks a dep's STUCK, and the
			// only one that distinguishes all six states.
			surface: "peek",
			open:    func(m *Model) { m.selectID("t-solo", false); press(m, "space") },
			want: []string{
				"epic waits on",
				"e-open (1/5) 開いている箱",
				"e-stuck (1/4) STUCK 詰まった箱",
				"e-ghost",
				"e-closed (3/3) 閉じた箱 (closed)",
				"e-miss (missing)",
				"e-sat (satisfied)",
			},
			notWant: []string{
				"e-ghost (missing)",   // open, merely unresolvable — never furrow's [?]
				"e-ghost (satisfied)", // and never the reassuring word either
				"e-open (1/5) STUCK",  // only e-stuck is stuck
			},
		},
		{
			// The box overview collapses stuck into open, and shows a
			// satisfied dep as the bare id.
			surface: "box overview strip",
			open: func(m *Model) {
				m.boxes.all = true
				m.openBoxes()
				for _, r := range m.buildBoxes().Rows {
					if r.ID == "e-wait" {
						m.boxes.sel = r.Key
					}
				}
			},
			want: []string{
				"waits on",
				"e-open (1/5) 開いている箱",
				"e-stuck (1/4) 詰まった箱", // no STUCK marker here
				"e-ghost",
				"e-closed (3/3) 閉じた箱 (closed)",
				"e-miss (missing)",
				"e-sat (satisfied)",
			},
			notWant: []string{
				"e-ghost (missing)",
				"e-stuck (1/4) STUCK", // the strip marks no dep's stuck state
				"e-sat (2/6)",         // and shows a satisfied dep as the bare id
			},
		},
		{
			// The overlay's list is the editing surface, so every row is a
			// handle and a satisfied dep keeps its numbers. One glyph for
			// every open state.
			surface: "epic overlay deps list",
			open: func(m *Model) {
				m.toggleSlice()
				m.sliceField = sliceEpic
				m.sliceEpicAll = true
				for i, r := range m.sliceRows() {
					if r.value == "e-wait" {
						m.sliceIdx = i
					}
				}
				press(m, "m")
				if m.epic == nil {
					return
				}
				m.epic.menuIdx = int(epicFieldDeps)
				m.openEpicField(epicFieldDeps, m.b.Epic("e-wait"))
			},
			want: []string{
				glyphOpen + " e-open (1/5) 開いている箱",
				glyphOpen + " e-stuck (1/4) 詰まった箱",
				glyphOpen + " e-ghost",
				glyphDone + " e-closed (3/3) 閉じた箱 (closed)",
				glyphDone + " e-miss (missing)",
				glyphDone + " e-sat (2/6) 満了した箱 (satisfied)", // the numbers, unlike the other two
			},
			notWant: []string{
				glyphOpen + " e-ghost (missing)",
				glyphDone + " e-ghost", // an open dep never takes the done glyph
				"e-stuck (1/4) STUCK",  // the list marks no dep's stuck state
			},
		},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			m := allDepStatesBoard(t, 400)
			tc.open(m)
			out := frame(m)
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("the %s must carry %q", tc.surface, w)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(out, w) {
					t.Errorf("the %s must NOT carry %q", tc.surface, w)
				}
			}
		})
	}
}

// furrow's words for a box, in the order both surfaces state them. Nothing
// pinned the ORDER before, on either site, and both slicemode.go and
// boxboardview.go carry comments promising it is the same one — so a
// reordering was a silent, green regression.
//
// bite-exempt: it pins behaviour that already existed; boxHead and boxMeta
// only moved where the composition lives.
func TestTheTwoBoxFactSurfacesStateTheSameChipsInTheSameOrder(t *testing.T) {
	t.Run("the box overview's strip carries the box's whole record", func(t *testing.T) {
		m := allDepStatesBoard(t, 400)
		m.boxes.all = true
		m.openBoxes()
		for _, r := range m.buildBoxes().Rows {
			if r.ID == "e-wait" {
				m.boxes.sel = r.Key
			}
		}
		const want = "2/9 done · active · STUCK · " +
			"repos tomo/a,tomo/b · labels refactor,bug · meta k1,k2"
		if !strings.Contains(frame(m), want) {
			t.Errorf("the strip must carry %q", want)
		}
	})

	// One line, so it drops labels and meta and carries furrow's open_deps
	// count instead — the strip resolves those ids on a line of its own.
	t.Run("the slice panel's readout is the shorter set plus waits-on", func(t *testing.T) {
		m := allDepStatesBoard(t, 400)
		m.toggleSlice()
		m.sliceField = sliceEpic
		m.sliceEpicAll = true
		for i, r := range m.sliceRows() {
			if r.value == "e-wait" {
				m.sliceIdx = i
			}
		}
		const want = "2/9 done · active · STUCK · " +
			"waits on 3 · repos tomo/a,tomo/b"
		out := frame(m)
		if !strings.Contains(out, want) {
			t.Errorf("the readout must carry %q", want)
		}
		if strings.Contains(out, "labels refactor") || strings.Contains(out, "meta k1") {
			t.Error("the readout is one line: labels and meta belong to the strip alone")
		}
	})
}

// The two dep lines are gated on DIFFERENT fields and it matters. The peek
// renders its line only while furrow still reports an open dep, the same
// open_deps the slice panel counts for →N; the box overview renders over Deps
// and states which edges are settled, because it is the surface where the
// board's handful of epic-to-epic edges are visible at all.
//
// A box whose every dep is satisfied separates them, and nothing pinned it:
// changing the strip's gate to open_deps left the whole repo green (found in
// review of #120).
//
// bite-exempt: it pins behaviour that already existed; the gates did not move.
func TestTheDepLineGatesDifferOnASettledBox(t *testing.T) {
	settled := func(t *testing.T) *board.Board {
		t.Helper()
		return board.NewBoard(
			[]*board.Task{{ID: "t-solo", Title: "箱の中の一枚", Status: "backlog", Priority: 10, Epic: "e-done"}},
			// Deps, but none of them open: furrow's epic-dep-done.
			board.EpicInfo{ID: "e-done", Title: "待ち終わった箱", Done: 1, Total: 3,
				Deps: []string{"e-sat", "e-closed"}},
			board.EpicInfo{ID: "e-sat", Title: "満了した箱", Done: 2, Total: 6},
			board.EpicInfo{ID: "e-closed", Title: "閉じた箱", Done: 3, Total: 3,
				Lane: board.FixtureEpicLane("achieved"), ClosedAt: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)},
		)
	}

	t.Run("the peek says nothing — the box waits on nothing", func(t *testing.T) {
		m := New(memstore.NewWith(settled(t)), Options{})
		m.Update(tea.WindowSizeMsg{Width: 400, Height: 50})
		m.selectID("t-solo", false)
		press(m, "space")
		if strings.Contains(frame(m), "epic waits on") {
			t.Error("every dep is settled, so the peek shows no line — as the panel shows no arrow")
		}
	})

	t.Run("the box overview still lists them, settled", func(t *testing.T) {
		m := New(memstore.NewWith(settled(t)), Options{})
		m.Update(tea.WindowSizeMsg{Width: 400, Height: 50})
		m.boxes.all = true
		m.openBoxes()
		for _, r := range m.buildBoxes().Rows {
			if r.ID == "e-done" {
				m.boxes.sel = r.Key
			}
		}
		out := frame(m)
		if !strings.Contains(out, "waits on") {
			t.Fatal("the strip lists every edge, open or not — it is where the board's epic edges are visible")
		}
		for _, w := range []string{"e-sat (satisfied)", "e-closed (3/3) 閉じた箱 (closed)"} {
			if !strings.Contains(out, w) {
				t.Errorf("the strip must carry %q", w)
			}
		}
	})
}

// waitingBoard is one box furrow reports WAITING (#321) and the parked member
// it waits on. The instant is 2027-03-30 in UTC and 2027-03-31 in the pinned
// JST calendar, so a surface dating it in the wrong zone reads a day early.
func waitingBoard(t *testing.T) *Model {
	t.Helper()
	t.Cleanup(board.SetClock(nil, func() *time.Location { return time.FixedZone("JST", 9*3600) }))
	until := time.Date(2027, 3, 30, 15, 0, 0, 0, time.UTC)
	b := board.NewBoard(
		[]*board.Task{{ID: "t-cold", Title: "寝かせる一枚", Status: "icebox", Priority: 10, Epic: "e-wait", Due: until}},
		board.EpicInfo{ID: "e-wait", Title: "熟成を待つ箱", Total: 1, MemberRepos: []string{"tomo/a"},
			WaitUntil: until, WaitTask: "t-cold"},
	)
	m := New(memstore.NewWith(b), Options{})
	m.Update(tea.WindowSizeMsg{Width: 240, Height: 50})
	return m
}

// The four sites that spell a box's OWN STUCK spell furrow's waiting where it
// would go, as `waiting until <day> (<task>)` with the day in the board's
// calendar — one composition (boxWaiting) — and the rows carry the one-cell
// mark. The peek's dep ladder spells a DEP's STUCK and gains nothing: a dep on
// a waiting box reads as open, and that box's own row carries the mark.
func TestEverySurfaceSpellsWaitingUntilInTheBoardsCalendar(t *testing.T) {
	const want = "waiting until 2027-03-31 (t-cold)"
	t.Run("box strip", func(t *testing.T) {
		m := waitingBoard(t)
		m.openBoxes()
		for _, r := range m.buildBoxes().Rows {
			if r.ID == "e-wait" {
				m.boxes.sel = r.Key
			}
		}
		out := frame(m)
		if !strings.Contains(out, "0/1 done · "+want+" · repos tomo/a") {
			t.Errorf("the strip must carry %q:\n%s", want, out)
		}
		if !strings.Contains(out, "0/1 "+glyphWaiting) {
			t.Errorf("the row must carry the %s mark:\n%s", glyphWaiting, out)
		}
		if !strings.Contains(out, "1 waiting until a date") || strings.Contains(out, "waiting on boxes") {
			t.Errorf("the header must count the box as waiting until a date, and nothing as waiting on boxes:\n%s", out)
		}
	})
	t.Run("slice readout", func(t *testing.T) {
		m := waitingBoard(t)
		m.toggleSlice()
		m.sliceField = sliceEpic
		for i, r := range m.sliceRows() {
			if r.value == "e-wait" {
				m.sliceIdx = i
				if !strings.HasSuffix(r.text(), glyphWaiting) {
					t.Errorf("the panel row must end in the %s mark: %q", glyphWaiting, r.text())
				}
			}
		}
		if out := frame(m); !strings.Contains(out, "0/1 done · "+want+" · repos tomo/a") {
			t.Errorf("the readout must carry %q:\n%s", want, out)
		}
	})
	// At the 240-column floor the readout has 124 cells beside the epic
	// axis' opening note (115 cells); a 111-cell head (the chip and a
	// 104-cell title) plus the meta is 172, and the cut once fell inside the
	// wait chip — the one place the day and the member are named (t-jknk).
	// `repos` yields first, then the title's tail; the wait stays, and so
	// does a closed box's date, whole.
	t.Run("slice readout at the floor keeps the wait", func(t *testing.T) {
		m := waitingBoard(t)
		long := strings.Repeat("会場側の最終回答を待つ", 4) + "非常に長い箱の題" // 52 chars, 104 cells
		if w := lg.Width(long); w != 104 {
			t.Fatalf("the title is %d cells, the comment says 104", w)
		}
		box := m.b.Epic("e-wait")
		box.Title = long
		m.toggleSlice()
		m.sliceField = sliceEpic
		m.noteSliceAxis()
		if w := lg.Width(m.status); w != 115 {
			t.Fatalf("the epic axis' opening note is %d cells, the comment says 115", w)
		}
		for i, r := range m.sliceRows() {
			if r.value == "e-wait" {
				m.sliceIdx = i
			}
		}
		line := ansiStrip(m.statusLine())
		if lg.Width(line) > 240 {
			t.Fatalf("the status row overflows the floor: %d cells", lg.Width(line))
		}
		if !strings.Contains(line, "0/1 done · "+want) {
			t.Errorf("the readout must keep the counts and the wait at 240 cells: %q", line)
		}
		if strings.Contains(line, "repos tomo/a") || !strings.Contains(line, "…  0/1 done") || !strings.HasPrefix(line, "e-wait ") {
			t.Errorf("repos must yield first, then the title's tail behind an ellipsis, the id kept: %q", line)
		}
		if !strings.Contains(line, "esc leaves") {
			t.Errorf("the panel's note must keep the row's right end: %q", line)
		}
		// A closed box keeps its date whole: the title yields around it.
		box.Lane, box.ClosedAt = board.FixtureEpicLane("achieved"), time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)
		m.sliceEpicAll = true
		m.noteSliceAxis()
		for i, r := range m.sliceRows() {
			if r.value == "e-wait" {
				m.sliceIdx = i
			}
		}
		if line := ansiStrip(m.statusLine()); !strings.Contains(line, "…  closed 2027-04-01  0/1 done · achieved · "+want) {
			t.Errorf("the closed date must stay whole beside the cut title: %q", line)
		}
		box.Lane, box.ClosedAt = board.EpicLane{}, time.Time{}
		m.sliceEpicAll = false
		m.Update(tea.WindowSizeMsg{Width: 400, Height: 50})
		if line := ansiStrip(m.statusLine()); !strings.Contains(line, long+"  0/1 done · "+want+" · repos tomo/a") {
			t.Errorf("at 400 cells the whole line fits: %q", line)
		}
	})
	t.Run("peek's epic line", func(t *testing.T) {
		m := waitingBoard(t)
		if !m.selectID("t-cold", false) {
			t.Fatal("t-cold is not on the synthetic board")
		}
		press(m, "space")
		// Its own part after the epic label (peek.go says why), so the two
		// are asserted apart: on this one-box board there is nothing else
		// the second string could belong to.
		out := frame(m)
		for _, s := range []string{"epic e-wait (0/1) 熟成を待つ箱", "epic " + want} {
			if !strings.Contains(out, s) {
				t.Errorf("the peek's epic line must carry %q:\n%s", s, out)
			}
		}
	})
	t.Run("epic overlay's derived line", func(t *testing.T) {
		m := waitingBoard(t)
		m.toggleSlice()
		m.sliceField = sliceEpic
		m.enterEpic("e-wait")
		if out := frame(m); !strings.Contains(out, "0/1 done · "+want) {
			t.Errorf("the overlay's derived line must carry %q:\n%s", want, out)
		}
	})
}

// The peek's dep STUCK must be a MARKER, not body text — peek.go's own words.
// frame() strips ANSI, so every other assertion in this file is blind to that:
// replacing the warn style with a bare string passes the whole repo (found in
// review of #120). This one reads the styled frame.
//
// The box itself is NOT stuck here, deliberately: the peek's own-epic line
// spells a STUCK of its own in the same style, so a board where both are stuck
// cannot tell which one the assertion found.
//
// bite-exempt: it pins behaviour that already existed.
func TestTheStuckDepMarkerIsStyled(t *testing.T) {
	b := board.NewBoard(
		[]*board.Task{{ID: "t-solo", Title: "箱の中の一枚", Status: "backlog", Priority: 10, Epic: "e-wait"}},
		board.EpicInfo{ID: "e-wait", Title: "待つ箱", Done: 2, Total: 9,
			Deps: []string{"e-stuck"}, OpenDeps: []string{"e-stuck"}},
		board.EpicInfo{ID: "e-stuck", Title: "詰まった箱", Done: 1, Total: 4, Stuck: true},
	)
	m := New(memstore.NewWith(b), Options{})
	m.Update(tea.WindowSizeMsg{Width: 400, Height: 50})
	m.selectID("t-solo", false)
	press(m, "space")

	styled := m.View().Content
	if !strings.Contains(frame(m), "e-stuck (1/4) STUCK 詰まった箱") {
		t.Fatal("setup: the dep line must carry the stuck dep")
	}
	if !strings.Contains(styled, m.th.warn.Render("STUCK")) {
		t.Error("the dep line's STUCK must carry the warn style — dim body text is the one thing it must not be")
	}
}

// The over-budget readout has a headless frame: the fixture's longest head
// is 59 cells, so the demo gives a box a 104-cell title and a waiting member.
func TestSliceCutDemoShowsTheYieldOrderAtTheFloor(t *testing.T) {
	out, err := New(memstore.New(), Options{}).Dump(240, 40, "slicecut", true)
	if err != nil {
		t.Fatal(err)
	}
	row := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "waiting until 2027-03-31 (t-cold)") {
			row = l
		}
	}
	if row == "" || strings.Contains(row, "repos ") || !strings.Contains(row, "…  ") || !strings.Contains(row, "slice by epic") {
		t.Errorf("-demo slicecut must show the cut title, the whole wait and the panel's note on one row:\n%s", out)
	}
}
