package memstore

import (
	"maps"
	"slices"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/akira-toriyama/ridge/internal/board"
)

func fixtureGraph(t *testing.T) (*board.Board, *board.Graph) {
	t.Helper()
	b := New().Board()
	return b, board.NewGraph(b)
}

func TestGraphAgreesWithFixtureFacts(t *testing.T) {
	b, g := fixtureGraph(t)

	// Epics are ENTITIES — no lane, no card — and their hand-written
	// Done/Total mirror `furrow epic ls --all`, so EVERY epic's numbers must
	// agree with the member lanes the fixture actually holds (a count edited on
	// one side only is exactly how a hand-kept snapshot rots). EpicsAll, not
	// Epics: the closed box is the one nothing else on this board looks at, so
	// it is the one that would rot unwatched.
	for _, e := range b.EpicsAll() {
		var members, membersDone int
		for _, task := range b.Tasks() {
			if task.Epic != e.ID {
				continue
			}
			members++
			if g.IsDone(task.ID) {
				membersDone++
			}
		}
		if members != e.Total || membersDone != e.Done {
			t.Errorf("%s reports %d/%d, members measure %d/%d",
				e.ID, e.Done, e.Total, membersDone, members)
		}
	}
	if e := b.Epic("e-fw2m"); e == nil || e.Total != 18 {
		t.Errorf("e-fw2m must stay the 18-member main box: %+v", e)
	}

	// OpenDeps is hand-written the way Done/Total is, so the same rot check
	// applies — and over the --all read the rule is an EQUIVALENCE, not a
	// one-way implication: measured on furrow v5.0.0 with one box carrying an
	// open dep, a closed dep and a dangling one at once, open_deps was exactly
	// the open dep. So a dep is in OpenDeps if and only if it resolves here to
	// a box that is not closed. Anything weaker leaves the dangling shape
	// unpinned in both directions, which is where a wrong hand-edit would sit.
	for _, e := range b.EpicsAll() {
		open := map[string]bool{}
		for _, d := range e.OpenDeps {
			open[d] = true
			if !containsExact(e.Deps, d) {
				t.Errorf("%s: open dep %s is not in Deps at all", e.ID, d)
			}
		}
		for _, d := range e.Deps {
			de := b.Epic(d)
			if (de != nil && !de.Lane.Closed) != open[d] {
				t.Errorf("%s: dep %s — hand-written OpenDeps disagrees with what furrow would derive "+
					"(resolves=%t, waiting=%t)", e.ID, d, de != nil, open[d])
			}
		}
	}
	// The edges cover every rendering state the UI distinguishes: a wait on an
	// OPEN box, a resolved-away dep the read shows CLOSED, a resolved-away dep
	// it cannot resolve at all, and a stuck epic below.
	if e := b.Epic("e-c4mt"); len(e.OpenDeps) != 1 || e.OpenDeps[0] != "e-fw2m" {
		t.Errorf("e-c4mt OpenDeps = %v, want [e-fw2m] — e-2b7h closed, e-x0k9 unresolvable", e.OpenDeps)
	}
	if b.Epic("e-x0k9") != nil {
		t.Error("e-x0k9 must stay UNRESOLVABLE: it is the fixture's dangling-edge shape")
	}
	// The closed box: served, resolvable, and out of the default population.
	// All three at once — resolvable-but-listed would put a finished box in the
	// file-under picker, and served-but-unresolvable would be the old bug.
	closed := b.Epic("e-2b7h")
	if closed == nil || closed.ClosedAt.IsZero() || !closed.Lane.Closed {
		t.Fatalf("e-2b7h must be served as a CLOSED box: %+v", closed)
	}
	for _, e := range b.Epics() {
		if e.ID == "e-2b7h" {
			t.Error("a closed box must not reach Epics() — that slice is indexed as a picker")
		}
	}
	stuck := false
	for _, e := range b.Epics() {
		stuck = stuck || e.Stuck
	}
	if !stuck {
		t.Error("the fixture must keep one stuck epic — the warn glyph's only fixture site")
	}

	// The two repo sets are hand-written the way Done/Total are, so the same
	// rot check applies: MemberRepos is every member's repos, Repos those of the
	// members that are not finished, shelved or dropped.
	limit := b.EpicRules().MaxActivePerRepo
	active, clash, differ := 0, false, false
	held := map[string]int{}
	for _, e := range b.EpicsAll() {
		uses, belongs := map[string]bool{}, map[string]bool{}
		for _, task := range b.Tasks() {
			if task.Epic != e.ID {
				continue
			}
			for _, r := range task.Repos {
				belongs[r] = true
				if !b.IsTerminal(task.Status) {
					uses[r] = true
				}
			}
		}
		if got, want := e.Repos, slices.Sorted(maps.Keys(uses)); !slices.Equal(got, want) {
			t.Errorf("%s: Repos = %v, its unfinished members use %v", e.ID, got, want)
		}
		if got, want := e.MemberRepos, slices.Sorted(maps.Keys(belongs)); !slices.Equal(got, want) {
			t.Errorf("%s: MemberRepos = %v, its members name %v", e.ID, got, want)
		}
		differ = differ || len(e.Repos) != len(e.MemberRepos)
		if e.Lane.Closed == e.ClosedAt.IsZero() {
			t.Errorf("%s: in %s, closed at %v — the stamp and the lane disagree", e.ID, e.Lane.Name, e.ClosedAt)
		}
		if e.Stuck && !e.Lane.Active {
			t.Errorf("%s is stuck in %s; furrow reports that of active boxes alone", e.ID, e.Lane.Name)
		}
		if e.Lane.Active {
			active++
			for _, r := range e.Repos {
				if held[r]++; held[r] > limit {
					t.Errorf("%s has %d active boxes; furrow allows %d", r, held[r], limit)
				}
			}
		}
	}
	if active == 0 {
		t.Error("the fixture must keep one active box — the ▶ marker's only site")
	}
	if !differ {
		t.Error("no box belongs to a repo it does not use — the two sets have no site that tells them apart")
	}

	// The move into the active lane needs a REFUSAL site too. Without it the
	// precondition the overlay renders is unreachable headless.
	inLane := map[string]bool{}
	for _, e := range b.EpicsAll() {
		inLane[e.Lane.Name] = true
		if repo, _ := b.ActiveClash(e.ID); !e.Lane.Closed && repo != "" {
			clash = true
		}
	}
	if !clash {
		t.Error("no box is kept out of the active lane by the limit — the precondition has no fixture site")
	}
	for _, l := range b.EpicLanes() {
		if !inLane[l.Name] {
			t.Errorf("no box in %s — that lane's mark has no headless frame", l.Name)
		}
	}

	// A start still ahead, and a series that counts from one: `(not yet)` and
	// the date-less due are drawn from this task alone.
	series := false
	for _, task := range b.Tasks() {
		series = series || g.StartAhead(task.ID) && task.Repeat != "" && task.Due.IsZero() && task.RepeatAnchor.Equal(task.Start)
	}
	if !series {
		t.Error("the fixture must keep one series held back by its start — if the date has arrived, move it")
	}

	// t-jv3j depends on t-ehk7 (open) and t-t38k (done).
	got := g.BlockedBy("t-jv3j")
	if len(got) != 1 || got[0] != "t-ehk7" {
		t.Errorf("BlockedBy(t-jv3j) = %v, want [t-ehk7]", got)
	}

	// No dangling deps and no cycles in the fixture — the same facts measured
	// over the real 658-task board.
	for _, task := range b.Tasks() {
		for _, d := range task.Deps {
			if !g.Known(d) {
				t.Errorf("%s has a dangling dep %s", task.ID, d)
			}
		}
	}
}

// The real board's task titles, in display cells (the ridge repo's 107,
// lipgloss.Width, 2026-09-15): p50 81, p90 153, p99 193, max 229; every repo
// together, p90 160. The fixture peaked at 85, so one ridge title in ten had
// no headless frame at all (t-360e). Five titles now sit in those bands on
// purpose, spread over backlog, in-progress and done because the card, the
// table and the sweep each wrap or truncate on their own; this pins the
// bands with no slack (the fixture holds exactly five at 150+) so a single
// retitle cannot quietly shrink the fixture back under the real board.
// WaitUntil/WaitTask are hand-written like Done/Total/Stuck, so the same rot
// check applies, against furrow's rule (#321): the named member is the box's
// own, parked (a terminal lane other than done), carries exactly that due,
// the due is still ahead of the clock, and no member is open — which is also
// what makes waiting exclusive with stuck. The clock is the wall clock on
// purpose: the day the fixture's due arrives, furrow would stop reporting
// the box waiting, and this is the test that says so. One such box must
// exist: it is the ⧗ marker's only fixture site.
func TestFixtureWaitingBoxAgreesWithItsMembers(t *testing.T) {
	b := New().Board()
	waiting := 0
	for _, e := range b.EpicsAll() {
		if e.WaitUntil.IsZero() != (e.WaitTask == "") {
			t.Errorf("%s: WaitUntil %v and WaitTask %q must be set together", e.ID, e.WaitUntil, e.WaitTask)
		}
		if e.WaitTask == "" {
			continue
		}
		waiting++
		if e.Stuck {
			t.Errorf("%s is both stuck and waiting; furrow reports one or the other", e.ID)
		}
		if n := len(b.OpenMembers(e.ID)); n != 0 {
			t.Errorf("%s waits with %d member(s) still open; furrow reports waiting only once none is", e.ID, n)
		}
		tk := b.Task(e.WaitTask)
		switch {
		case tk == nil:
			t.Errorf("%s waits on %s, which is not on the board", e.ID, e.WaitTask)
		case tk.Epic != e.ID:
			t.Errorf("%s waits on %s, a member of %q", e.ID, e.WaitTask, tk.Epic)
		case !b.IsTerminal(tk.Status) || b.DoneLane() == tk.Status:
			t.Errorf("%s waits on %s in lane %s; the member must be parked (terminal, not done)", e.ID, e.WaitTask, tk.Status)
		case !tk.Due.Equal(e.WaitUntil):
			t.Errorf("%s waits until %v but %s is due %v", e.ID, e.WaitUntil, e.WaitTask, tk.Due)
		}
		if !e.WaitUntil.After(board.Now()) {
			t.Errorf("%s waits until %v, which has arrived: furrow reports waiting only while the due is ahead — move the fixture's due", e.ID, e.WaitUntil)
		}
	}
	if waiting == 0 {
		t.Error("the fixture must keep one waiting box — the ⧗ marker's only fixture site")
	}
}

func TestFixtureTitlesReachTheRealBoardsBands(t *testing.T) {
	b := New().Board()
	lanesAt150 := map[string]bool{}
	var at150, at190, at220 int
	for _, task := range b.Tasks() {
		w := lipgloss.Width(task.Title)
		if w >= 150 {
			at150++
			lanesAt150[task.Status] = true
		}
		if w >= 190 {
			at190++
		}
		if w >= 220 {
			at220++
		}
	}
	if at150 < 5 || at190 < 1 || at220 < 1 {
		t.Errorf("titles ≥150/≥190/≥220 cells: %d/%d/%d, want at least 5/1/1", at150, at190, at220)
	}
	for _, lane := range []string{"backlog", "in-progress", "done"} {
		if !lanesAt150[lane] {
			t.Errorf("no title of 150+ cells in %s — that lane's surfaces have no long-title frame", lane)
		}
	}
}

// The fixture declares its calendar (fixtureZone, JST) the way the furrow
// adapter declares the board's: its dues are bound at 14:59:59Z, the last
// second of the day in JST, so the day a frame shows is the same on a UTC
// runner and an Auckland one (internal/cli varies TZ on a subprocess to
// prove that; here, under no pin, Zone() is the declaration itself).
func TestFixtureDeclaresItsCalendar(t *testing.T) {
	t.Cleanup(board.SetClock(nil, func() *time.Location { return nil }))
	t.Cleanup(func() { board.SetZone(nil) })
	_ = New()
	if board.Zone() != fixtureZone {
		t.Fatalf("Zone() = %v after New(), want fixtureZone — the fixture must declare it", board.Zone())
	}
	if got := ts("2026-09-30T14:59:59Z").In(board.Zone()).Format("2006-01-02"); got != "2026-09-30" {
		t.Errorf("a fixture due renders as %s, want 2026-09-30 — in Auckland it is the 1st", got)
	}
}
