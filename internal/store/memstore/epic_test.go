package memstore

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/akira-toriyama/ridge/internal/board"
)

// The fixture's epic writes are STORE-FIRST: unlike the Persist* no-ops they
// really apply, because nothing applied them locally. What they must NOT do is
// touch the derived half (Done/Total/Stuck/OpenDeps, all furrow's) or mutate a
// board already handed out.

func fixtureBox(t *testing.T, p *Store, id string) *board.EpicInfo {
	t.Helper()
	e := p.Board().Epic(id)
	if e == nil {
		t.Fatalf("%s is not a box on the fixture board", id)
	}
	return e
}

func TestEpicSetAppliesTheStoredFieldsOnly(t *testing.T) {
	p := New()
	before := *fixtureBox(t, p, "e-c4mt")

	title, goal := "冬キャンプ 2026-27 — 改題", "新しいゴール"
	if err := p.EpicSet("e-c4mt", board.EpicPatch{
		Title: &title, Goal: &goal,
		AddLabels: []string{"onsen"}, RmLabels: []string{"gear"},
		SetMeta: map[string]string{"origin": "上書き", "new": "値"},
		RmMeta:  []string{"season"},
	}); err != nil {
		t.Fatalf("epic set: %v", err)
	}

	got := fixtureBox(t, p, "e-c4mt")
	switch {
	case got.Title != title:
		t.Errorf("title = %q, want %q", got.Title, title)
	case got.Goal != goal:
		t.Errorf("goal = %q, want %q", got.Goal, goal)
	case !slices.Contains(got.Labels, "onsen") || slices.Contains(got.Labels, "gear"):
		t.Errorf("labels = %v, want [onsen]", got.Labels)
	case got.Meta["origin"] != "上書き" || got.Meta["new"] != "値":
		t.Errorf("meta = %v", got.Meta)
	}
	if _, still := got.Meta["season"]; still {
		t.Error("--rm-meta left the key behind")
	}

	// The derived half is furrow's, and an `epic set` does not change it.
	if got.Done != before.Done || got.Total != before.Total || got.Stuck != before.Stuck ||
		!slices.Equal(got.Repos, before.Repos) || !slices.Equal(got.MemberRepos, before.MemberRepos) {
		t.Errorf("a set touched the derived values: %d/%d stuck=%v, want %d/%d stuck=%v",
			got.Done, got.Total, got.Stuck, before.Done, before.Total, before.Stuck)
	}
	if len(got.OpenDeps) != len(before.OpenDeps) {
		t.Errorf("a set touched OpenDeps: %v, want %v", got.OpenDeps, before.OpenDeps)
	}

	// An empty patch is refused, exactly as furrow refuses `epic set` with no
	// change flag.
	if err := p.EpicSet("e-c4mt", board.EpicPatch{}); err == nil {
		t.Error("an empty patch was accepted")
	}
	if err := p.EpicSet("e-nope", board.EpicPatch{Goal: &goal}); err == nil {
		t.Error("a set on an unknown box was accepted")
	}
}

// The lane must move, or no -demo could show a box opened for work — and the
// limit must hold, or the fixture reaches a board furrow refuses to produce.
func TestEpicMoveChangesTheLaneAndHoldsTheLimit(t *testing.T) {
	p := New()

	// e-c4mt uses the repo the fixture's two active boxes use, and two is the
	// limit.
	if _, err := p.EpicMove("e-c4mt", "active", ""); err == nil {
		t.Error("a third active box for tomo/kyushu-trip was accepted — " +
			"that is a board furrow cannot produce")
	}
	if got := fixtureBox(t, p, "e-c4mt").Lane.Name; got != "shortlist" {
		t.Errorf("the refused move left the box in %q, want shortlist", got)
	}

	// Freeing a slot makes the same move land.
	res, err := p.EpicMove("e-fw2m", "someday", "")
	if err != nil {
		t.Fatalf("move out of the active lane: %v", err)
	}
	if got := fixtureBox(t, p, "e-fw2m").Lane; got != board.FixtureEpicLane("someday") {
		t.Errorf("lane = %+v, want someday with its role", got)
	}
	// The fixture keeps no activation stamps, so it must not invent a suggestion,
	// and a move to an open lane leaves nothing to disclose.
	if res.Previous.ID != "" || res.LeftOpen != nil {
		t.Errorf("report = %+v, want empty", res)
	}
	if _, err := p.EpicMove("e-c4mt", "active", "テスト: 理由も受け取る"); err != nil {
		t.Fatalf("move into the slot just freed: %v", err)
	}
	if !fixtureBox(t, p, "e-c4mt").Lane.Active {
		t.Error("the move did not land")
	}

	if _, err := p.EpicMove("e-nope", "active", ""); err == nil {
		t.Error("moving an unknown box was accepted")
	}
	if _, err := p.EpicMove("e-c4mt", "no-such-lane", ""); err == nil {
		t.Error("an unknown lane was accepted")
	}

	// A box with no task uses no repo, so it takes no slot and no limit stops it.
	bare, err := p.EpicAdd("task を持たない箱", board.EpicAddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.EpicMove(bare, "active", ""); err != nil {
		t.Errorf("a box using no repo was refused the active lane: %v", err)
	}
}

// furrow reports stuck of active boxes alone, so a box leaving the lane must
// not keep saying it.
func TestLeavingTheActiveLaneEndsStuck(t *testing.T) {
	p := New()
	if !fixtureBox(t, p, "e-9wtv").Stuck {
		t.Fatal("premise: e-9wtv is the fixture's stuck box")
	}
	if _, err := p.EpicMove("e-9wtv", "standing", ""); err != nil {
		t.Fatal(err)
	}
	if fixtureBox(t, p, "e-9wtv").Stuck {
		t.Error("a box outside the active lane is still reported stuck")
	}
}

// The served order is furrow's: the board's epic lanes, by id inside one. A
// move re-files the box, as the re-read of a real board would.
func TestBoxesAreServedInLaneOrder(t *testing.T) {
	p := New()
	ids := func() string {
		var out []string
		for _, e := range p.Board().EpicsAll() {
			out = append(out, e.ID)
		}
		return strings.Join(out, " ")
	}
	if got, want := ids(), "e-9wtv e-fw2m e-c4mt e-m8kd e-7q1m e-p3dx e-2b7h e-3v8p"; got != want {
		t.Errorf("order = %s\n want %s", got, want)
	}
	if _, err := p.EpicMove("e-9wtv", "dropped", ""); err != nil {
		t.Fatal(err)
	}
	if got, want := ids(), "e-fw2m e-c4mt e-m8kd e-7q1m e-p3dx e-2b7h e-3v8p e-9wtv"; got != want {
		t.Errorf("order after the move = %s\n want %s", got, want)
	}
}

func TestEpicDepAddAndRm(t *testing.T) {
	p := New()
	if err := p.EpicDepAdd("e-9wtv", "e-p3dx"); err != nil {
		t.Fatalf("dep add: %v", err)
	}
	if got := fixtureBox(t, p, "e-9wtv").Deps; len(got) != 1 || got[0] != "e-p3dx" {
		t.Errorf("deps = %v, want [e-p3dx]", got)
	}
	// Idempotent, like furrow's own add.
	if err := p.EpicDepAdd("e-9wtv", "e-p3dx"); err != nil {
		t.Errorf("a repeated dep add must be a no-op, got %v", err)
	}
	if got := fixtureBox(t, p, "e-9wtv").Deps; len(got) != 1 {
		t.Errorf("deps = %v, want one edge after the repeat", got)
	}
	if err := p.EpicDepAdd("e-9wtv", "e-9wtv"); err == nil {
		t.Error("a box was allowed to wait on itself")
	}
	if got := fixtureBox(t, p, "e-9wtv").OpenDeps; len(got) != 1 || got[0] != "e-p3dx" {
		t.Errorf("open deps = %v, want [e-p3dx] — a wait on an OPEN box is a wait", got)
	}

	// An edge onto a box the read serves as CLOSED is settled the moment it is
	// made, so it must not show up as a wait. This is the half the --all read
	// changed: before it, no served box was ever closed.
	if err := p.EpicDepAdd("e-9wtv", "e-2b7h"); err != nil {
		t.Fatalf("dep add onto a closed box: %v", err)
	}
	box := fixtureBox(t, p, "e-9wtv")
	if !slices.Contains(box.Deps, "e-2b7h") {
		t.Errorf("deps = %v, want the closed edge recorded", box.Deps)
	}
	if slices.Contains(box.OpenDeps, "e-2b7h") {
		t.Errorf("open deps = %v, want the closed edge absent — it waits on nothing", box.OpenDeps)
	}

	// The edge worth removing most is the one whose target this board cannot
	// resolve at all: a hand-edited or merged shard leaves exactly that behind,
	// and requiring the target to resolve would refuse the removal. e-x0k9 is
	// the fixture's dangling-edge shape.
	if err := p.EpicDepRm("e-c4mt", "e-x0k9"); err != nil {
		t.Fatalf("removing a dangling epic dep: %v", err)
	}
	if got := fixtureBox(t, p, "e-c4mt").Deps; slices.Contains(got, "e-x0k9") {
		t.Errorf("deps = %v, want e-x0k9 gone", got)
	}
	if err := p.EpicDepRm("e-c4mt", "e-x0k9"); err == nil {
		t.Error("removing an absent edge was accepted; furrow refuses it")
	}
}

// A new box enters the default lane, and its id does not collide with a task's.
func TestEpicAddServesTheBox(t *testing.T) {
	p := New()
	id, err := p.EpicAdd("新しい箱", board.EpicAddOptions{
		Goal: "ゴール", Labels: []string{"gear"},
	})
	if err != nil {
		t.Fatalf("epic add: %v", err)
	}
	got := fixtureBox(t, p, id)
	if got.Title != "新しい箱" || got.Goal != "ゴール" || !got.Lane.Default {
		t.Errorf("added box = %+v", got)
	}
	if _, err := p.EpicAdd("   ", board.EpicAddOptions{}); err == nil {
		t.Error("a blank title was accepted")
	}

	// Reload discards it: rebuild() replays only added TASKS, and an epic edit
	// is an edit — Reload is the operation that discards edits. (An add's
	// survival exists so the fixture cannot lie about a created CARD.)
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if p.Board().Epic(id) != nil {
		t.Errorf("%s survived a reload; the fixture documents epic writes as session-only", id)
	}
}

// Board.Epics() hands out its internal slice and NewStoreBoard indexes into it
// by address, so an in-place epic edit would mutate the snapshot the UI thread
// is rendering — the one thing the port forbids.
func TestEpicWritesSwapInAFreshBoard(t *testing.T) {
	p := New()
	held := p.Board()
	// VALUES, not a struct copy: `before := *held.Epic(...)` copies the struct
	// but its Meta field still points at the SAME map, so comparing
	// got.Meta[k] against before.Meta[k] compares a map with itself and a
	// shallow cloneEpics rides green.
	wantGoal := held.Epic("e-c4mt").Goal
	wantOrigin := held.Epic("e-c4mt").Meta["origin"]
	wantDeps := len(held.Epic("e-c4mt").Deps)
	if wantOrigin == "" {
		t.Fatal("setup: e-c4mt must carry a meta origin for the aliasing check to mean anything")
	}

	goal := "書き換えたゴール"
	if err := p.EpicSet("e-c4mt", board.EpicPatch{Goal: &goal}); err != nil {
		t.Fatal(err)
	}
	if got := held.Epic("e-c4mt"); got.Goal != wantGoal {
		t.Errorf("the handed-out board changed under the reader: goal is now %q", got.Goal)
	}
	if p.Board() == held {
		t.Error("the store kept serving the same board object; a write must swap a fresh one in")
	}

	// The Meta MAP and the Deps SLICE are the two aliasing traps a shallow copy
	// leaves behind.
	if err := p.EpicSet("e-c4mt", board.EpicPatch{SetMeta: map[string]string{"origin": "別の値"}}); err != nil {
		t.Fatal(err)
	}
	if got := held.Epic("e-c4mt").Meta["origin"]; got != wantOrigin {
		t.Errorf("the handed-out board's meta map is aliased: origin is now %q, was %q", got, wantOrigin)
	}
	if err := p.EpicDepAdd("e-c4mt", "e-9wtv"); err != nil {
		t.Fatal(err)
	}
	if got := len(held.Epic("e-c4mt").Deps); got != wantDeps {
		t.Errorf("the handed-out board's deps slice is aliased: %d edges, was %d", got, wantDeps)
	}
}

// Two writes to the same box must both land. The persist queue serializes
// writes today, so this is not reachable from the model — but the port makes no
// such promise to a provider, and a read-modify-write split across the lock
// (clone outside, swap inside) silently drops whichever edit lost the race.
// Add holds its lock across the whole sequence; so must these.
func TestConcurrentEpicSetsDoNotLoseAnEdit(t *testing.T) {
	p := New()
	labels := []string{"gear", "bbq", "onsen", "bento"}

	var wg sync.WaitGroup
	for _, l := range labels {
		wg.Add(1)
		go func(label string) {
			defer wg.Done()
			if err := p.EpicSet("e-9wtv", board.EpicPatch{AddLabels: []string{label}}); err != nil {
				t.Errorf("set %s: %v", label, err)
			}
		}(l)
	}
	wg.Wait()

	got := fixtureBox(t, p, "e-9wtv")
	for _, l := range labels {
		if !slices.Contains(got.Labels, l) {
			t.Errorf("label %q was lost: labels = %v", l, got.Labels)
		}
	}
}

func TestEpicWriteDoesNotRaceWithAReader(t *testing.T) {
	p := New()
	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			b := p.Board()
			for _, e := range b.Epics() {
				_ = e.Title
				_ = e.MetaKeys()
				_, _ = b.ActiveClash(e.ID)
			}
		}
	}()

	for i := 0; i < 20; i++ {
		goal := "並行に書くゴール"
		if err := p.EpicSet("e-c4mt", board.EpicPatch{Goal: &goal}); err != nil {
			t.Fatalf("set %d: %v", i, err)
		}
		for _, lane := range []string{"someday", "active"} {
			if _, err := p.EpicMove("e-9wtv", lane, ""); err != nil {
				t.Fatalf("move %d to %s: %v", i, lane, err)
			}
		}
	}
	close(stop)
	wg.Wait()
}

// Settling the other boxes' waits is the same rule EpicDepRm follows — the →N
// readout must not count an edge that is no longer waiting.
func TestEpicDoneClosesTheBoxAndSettlesTheWaitsOnIt(t *testing.T) {
	p := New()
	if got := fixtureBox(t, p, "e-c4mt").OpenDeps; !slices.Contains(got, "e-fw2m") {
		t.Fatalf("the fixture must start with e-c4mt waiting on e-fw2m, got %v", got)
	}

	res, err := p.EpicDone("e-fw2m")
	if err != nil {
		t.Fatalf("epic done: %v", err)
	}
	if res.Previous.ID != "" {
		t.Errorf("previous = %+v, want the zero value — the fixture keeps no activation log", res.Previous)
	}
	box := fixtureBox(t, p, "e-fw2m")
	if !box.Lane.Done || box.ClosedAt.IsZero() {
		t.Errorf("lane %+v, closed %v — done must file the box in the done lane and stamp it", box.Lane, box.ClosedAt)
	}
	if got := fixtureBox(t, p, "e-c4mt").OpenDeps; slices.Contains(got, "e-fw2m") {
		t.Errorf("open deps = %v, want the wait on the just-closed box settled", got)
	}
	// And it leaves the default population, without leaving the board.
	for _, e := range p.Board().Epics() {
		if e.ID == "e-fw2m" {
			t.Error("a closed box must drop out of Epics()")
		}
	}
	if p.Board().Epic("e-fw2m") == nil {
		t.Error("a closed box must still resolve — the way back has nothing to name otherwise")
	}
}

// Moving out of a closed lane is the mirror. A move from one closed lane to the
// other is not: furrow keeps the day the box was first closed.
func TestEpicMoveOutOfAClosedLaneReopensTheBox(t *testing.T) {
	p := New()
	was := fixtureBox(t, p, "e-2b7h").ClosedAt
	if _, err := p.EpicMove("e-2b7h", "dropped", ""); err != nil {
		t.Fatal(err)
	}
	if got := fixtureBox(t, p, "e-2b7h").ClosedAt; !got.Equal(was) {
		t.Errorf("closed at %v after a move between closed lanes, want %v kept", got, was)
	}

	if _, err := p.EpicDone("e-fw2m"); err != nil {
		t.Fatalf("epic done: %v", err)
	}
	if _, err := p.EpicMove("e-fw2m", "someday", ""); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	box := fixtureBox(t, p, "e-fw2m")
	if box.Lane.Closed || !box.ClosedAt.IsZero() {
		t.Errorf("lane %+v, closed %v — an open box carries no stamp", box.Lane, box.ClosedAt)
	}
	if got := fixtureBox(t, p, "e-c4mt").OpenDeps; !slices.Contains(got, "e-fw2m") {
		t.Errorf("open deps = %v, want the wait on the reopened box back", got)
	}
	if p.Board().Epic("e-2b7h") == nil {
		t.Error("the OTHER closed box must survive an epic write — the set is rebuilt from EpicsAll")
	}
}

// The fixture's disclosure is the set the gate counts — non-terminal members —
// in furrow's read order (lane, priority, id). e-p3dx holds a done and an
// icebox member that Total − Done would call open, and the reserved box holds
// nothing, so one test covers "some" and "none" ([] not nil).
func TestEpicDoneDisclosesTheNonTerminalMembersInLaneOrder(t *testing.T) {
	p := New()
	if box := fixtureBox(t, p, "e-p3dx"); box.Total-box.Done != 4 {
		t.Fatalf("premise: e-p3dx must be 1/5 so Total − Done (4) differs from the open count, got %d/%d", box.Done, box.Total)
	}
	res, err := p.EpicDone("e-p3dx")
	if err != nil {
		t.Fatalf("epic done: %v", err)
	}
	got := make([]string, 0, len(res.LeftOpen))
	for _, m := range res.LeftOpen {
		got = append(got, m.ID+":"+m.Status)
	}
	want := []string{"t-m4kz:backlog", "t-kv82:in-progress", "t-w3np:in-progress"}
	if !slices.Equal(got, want) {
		t.Errorf("left open = %v, want %v — t-phgp (done) and t-q8dn (icebox) predate the close", got, want)
	}
	res, err = p.EpicDone("e-7q1m")
	if err != nil {
		t.Fatalf("epic done on the memberless box: %v", err)
	}
	if res.LeftOpen == nil || len(res.LeftOpen) != 0 {
		t.Errorf("a memberless box must answer [] (none), got %#v", res.LeftOpen)
	}
}

// A member whose status names no lane is open (furrow's IsTerminal is a set
// lookup) and sorts AFTER every lane, as furrow's laneRankOf ranks it — not
// first, which is where a raw LaneIndex of −1 would put it.
func TestEpicDoneRanksAnUnlanedMemberLast(t *testing.T) {
	p := NewWith(board.NewBoard([]*board.Task{
		{ID: "t-odd", Title: "棚の外", Status: "someday", Priority: 10, Epic: "e-box"},
		{ID: "t-late", Title: "後ろの列", Status: "in-progress", Priority: 10, Epic: "e-box"},
		{ID: "t-early", Title: "前の列", Status: "backlog", Priority: 10, Epic: "e-box"},
	}, board.EpicInfo{ID: "e-box", Title: "箱", Total: 3}))
	res, err := p.EpicDone("e-box")
	if err != nil {
		t.Fatalf("epic done: %v", err)
	}
	got := make([]string, 0, 3)
	for _, m := range res.LeftOpen {
		got = append(got, m.ID)
	}
	if want := []string{"t-early", "t-late", "t-odd"}; !slices.Equal(got, want) {
		t.Errorf("left open = %v, want %v", got, want)
	}
}
