package board

import (
	"strings"
	"testing"
	"time"
)

func mk(id, lane string, deps ...string) *Task {
	return &Task{ID: id, Title: id, Status: lane, Deps: deps}
}

func TestBlockedByCountsOnlyUnfinishedDeps(t *testing.T) {
	b := NewBoard([]*Task{
		mk("a", "ready", "b", "c"),
		mk("b", "done"),
		mk("c", "backlog"),
	})
	g := NewGraph(b)

	got := g.BlockedBy("a")
	if len(got) != 1 || got[0] != "c" {
		t.Errorf("BlockedBy(a) = %v, want [c] (b is done)", got)
	}
	if g.Actionable("a") {
		t.Error("a is in a next lane but has an open dep — not actionable")
	}
	if g.Actionable("c") {
		t.Error("c is in backlog, not a next lane — must not be actionable")
	}
}

func TestUnknownDepBlocks(t *testing.T) {
	b := NewBoard([]*Task{mk("a", "ready", "ghost")})
	g := NewGraph(b)
	if got := g.BlockedBy("a"); len(got) != 1 || got[0] != "ghost" {
		t.Errorf("an unknown dep must block (we cannot prove it is satisfied), got %v", got)
	}
	if g.Known("ghost") {
		t.Error("ghost is not on the board")
	}
	if g.Actionable("a") {
		t.Error("a depends on something unknown; it cannot be actionable")
	}
}

func TestReverseDeps(t *testing.T) {
	b := NewBoard([]*Task{
		mk("root", "backlog"),
		mk("other", "backlog"),
		mk("x", "ready", "root"),
		mk("y", "backlog", "root", "other"),
		mk("z", "done", "root"),
	})
	g := NewGraph(b)

	if got := g.Blocks("root"); strings.Join(got, ",") != "x,y,z" {
		t.Errorf("Blocks(root) = %v, want x,y,z", got)
	}
	// OpenBlocks is every open dependent; Frees is the part a close of root
	// actually releases — y stays held by other.
	if got := g.OpenBlocks("root"); strings.Join(got, ",") != "x,y" {
		t.Errorf("OpenBlocks(root) = %v, want x,y", got)
	}
	if got := g.Frees("root"); strings.Join(got, ",") != "x" {
		t.Errorf("Frees(root) = %v, want x", got)
	}
	if got := g.Frees("other"); len(got) != 0 {
		t.Errorf("Frees(other) = %v, want none: y still waits on root", got)
	}
	if got := g.Blocks("x"); len(got) != 0 {
		t.Errorf("Blocks(x) = %v, want none", got)
	}
}

// The edges Frees must not be fooled by: a dep listed twice is one blocker
// (once in the answer, not zero and not twice); a dep the board does not
// know keeps blocking, so the dependent is not freed; a subject already in
// done frees nothing — its dependents were freed when it closed.
func TestFreesGuards(t *testing.T) {
	b := NewBoard([]*Task{
		mk("root", "backlog"),
		mk("dup", "backlog", "root", "root"),
		mk("ghosted", "backlog", "root", "t-nowhere"),
		mk("closed", "done"),
		mk("after", "backlog", "closed"),
		mk("loop", "backlog", "loop"),
	})
	g := NewGraph(b)
	if got := g.Frees("root"); strings.Join(got, ",") != "dup" {
		t.Errorf("Frees(root) = %v, want dup once: the doubled dep is one blocker, the unknown dep still blocks ghosted", got)
	}
	if got := g.Frees("closed"); len(got) != 0 {
		t.Errorf("Frees(closed) = %v, want none: a done task frees nothing now", got)
	}
	if got := g.Frees("loop"); len(got) != 0 {
		t.Errorf("Frees(loop) = %v, want none: a task does not free itself", got)
	}
}

func TestTreeOfIsCycleSafeAndElidesDone(t *testing.T) {
	// A deliberate cycle: a -> b -> a. The real board has none, but a tree
	// walker that trusts that is a walker that hangs on the first bad merge.
	b := NewBoard([]*Task{
		mk("a", "backlog", "b"),
		mk("b", "backlog", "a"),
	})
	g := NewGraph(b)
	n := g.TreeOf("a", DirBlockedBy, 10)
	if depth(n) > 11 {
		t.Fatalf("cycle was not cut: depth %d", depth(n))
	}

	// A done blocker's own blockers are history, not context.
	b2 := NewBoard([]*Task{
		mk("top", "ready", "mid"),
		mk("mid", "done", "bottom"),
		mk("bottom", "backlog"),
	})
	n2 := NewGraph(b2).TreeOf("top", DirBlockedBy, 5)
	if len(n2.Children) != 1 {
		t.Fatalf("want one child, got %d", len(n2.Children))
	}
	kid := n2.Children[0]
	if !kid.Elided || len(kid.Children) != 0 {
		t.Errorf("a done subtree must be elided, got elided=%v children=%d", kid.Elided, len(kid.Children))
	}
}

func TestTreeOfDuplicatesSharedNodesRatherThanMerging(t *testing.T) {
	// lipgloss/v2's tree has no multi-parent support, so a DAG node reachable
	// twice is DRAWN twice and flagged, never silently merged.
	b := NewBoard([]*Task{
		mk("root", "backlog", "l", "r"),
		mk("l", "backlog", "shared"),
		mk("r", "backlog", "shared"),
		mk("shared", "backlog"),
	})
	n := NewGraph(b).TreeOf("root", DirBlockedBy, 5)
	var repeats int
	var walk func(*DepNode)
	walk = func(x *DepNode) {
		if x.Repeat {
			repeats++
		}
		for _, c := range x.Children {
			walk(c)
		}
	}
	walk(n)
	if repeats != 1 {
		t.Errorf("the second sighting of a shared node must be flagged Repeat, got %d", repeats)
	}
}

func depth(n *DepNode) int {
	d := 0
	for _, c := range n.Children {
		if x := depth(c); x > d {
			d = x
		}
	}
	return d + 1
}

// A node first reached AT the depth cap used to be recorded as "drawn" even
// though it was emitted as a bare childless leaf. When the walk later reached
// it by a SHORTER path it was flagged Repeat and not expanded, so the reader
// was told "you already saw this subtree above" while the earlier drawing had
// shown nothing — and everything under it, well inside the cap, disappeared.
func TestTreeOfExpandsANodeFirstSeenAtTheDepthCap(t *testing.T) {
	// root -> deep1 -> deep2 -> shared   (shared first met at depth 3)
	// root -> shared -> leaf             (and again at depth 1, where it fits)
	tasks := []*Task{
		{ID: "root", Status: "backlog", Deps: []string{"deep1", "shared"}},
		{ID: "deep1", Status: "backlog", Deps: []string{"deep2"}},
		{ID: "deep2", Status: "backlog", Deps: []string{"shared"}},
		{ID: "shared", Status: "backlog", Deps: []string{"leaf"}},
		{ID: "leaf", Status: "backlog"},
	}
	g := NewGraph(NewBoard(tasks))

	// A cap of 3 puts the deep sighting of `shared` exactly AT the cap.
	tree := g.TreeOf("root", DirBlockedBy, 3)

	var shallow *DepNode
	for _, c := range tree.Children {
		if c.ID == "shared" {
			shallow = c
		}
	}
	if shallow == nil {
		t.Fatal("`shared` is a direct dep of root and must appear as a child of it")
	}
	if shallow.Repeat {
		t.Error("the depth-1 sighting of `shared` is marked ↩seen, but the only earlier sighting was truncated at the cap and drew nothing")
	}
	if len(shallow.Children) == 0 {
		t.Error("`leaf` sits at depth 2, well inside the cap of 3, and was dropped from the tree entirely")
	}
}

// The Repeat marker must still fire for a genuine second sighting of a subtree
// that WAS expanded — that is the DAG-flattening contract.
func TestTreeOfStillMarksAGenuinelyRepeatedSubtree(t *testing.T) {
	tasks := []*Task{
		{ID: "root", Status: "backlog", Deps: []string{"a", "b"}},
		{ID: "a", Status: "backlog", Deps: []string{"shared"}},
		{ID: "b", Status: "backlog", Deps: []string{"shared"}},
		{ID: "shared", Status: "backlog", Deps: []string{"leaf"}},
		{ID: "leaf", Status: "backlog"},
	}
	g := NewGraph(NewBoard(tasks))
	tree := g.TreeOf("root", DirBlockedBy, 9)

	var sightings []*DepNode
	var walk func(*DepNode)
	walk = func(n *DepNode) {
		if n.ID == "shared" {
			sightings = append(sightings, n)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(tree)

	if len(sightings) != 2 {
		t.Fatalf("`shared` is reachable by two paths; got %d sightings", len(sightings))
	}
	expanded, repeats := 0, 0
	for _, s := range sightings {
		if s.Repeat {
			repeats++
		}
		if len(s.Children) > 0 {
			expanded++
		}
	}
	if expanded != 1 || repeats != 1 {
		t.Errorf("want exactly one expanded sighting and one ↩seen; got expanded=%d repeat=%d", expanded, repeats)
	}
}

// DepAdd mirrors `furrow set --add-dep`'s contract — every dep must exist, adding is
// acyclic and idempotent — so a form it refuses is a form the UI cannot even
// send. The persist's own verdict stays canonical; these only pin the mirror.
func TestDepAddValidatesLikeFurrow(t *testing.T) {
	b := NewBoard([]*Task{
		mk("a", "backlog", "b"),
		mk("b", "backlog", "c"),
		mk("c", "backlog"),
	})

	if err := b.DepAdd("ghost", "c"); err == nil {
		t.Error("adding a dep to an unknown task must refuse")
	}
	if err := b.DepAdd("a", "ghost"); err == nil {
		t.Error("a dep on an id not on the board must refuse (every dep must exist)")
	}
	if err := b.DepAdd("a", "a"); err == nil {
		t.Error("a self-dep must refuse")
	}
	if err := b.DepAdd("c", "a"); err == nil {
		t.Error("c→a closes the a→b→c chain into a cycle; must refuse")
	}
	if err := b.DepAdd("a", "b"); err != nil {
		t.Errorf("re-adding an existing dep is idempotent, got %v", err)
	}
	if got := strings.Join(b.Task("a").Deps, ","); got != "b" {
		t.Errorf("idempotent re-add must not duplicate: deps = %q", got)
	}

	if err := b.DepAdd("a", "c"); err != nil {
		t.Fatalf("a→c is a legal shortcut edge alongside a→b→c: %v", err)
	}
	if got := strings.Join(b.Task("a").Deps, ","); got != "b,c" {
		t.Errorf("deps = %q, want b,c", got)
	}
	if b.Task("a").Updated.IsZero() {
		t.Error("DepAdd must stamp Updated")
	}
}

func TestDepRmRemovesTheEdge(t *testing.T) {
	b := NewBoard([]*Task{
		mk("a", "ready", "b", "c"),
		mk("b", "backlog"),
		mk("c", "done"),
	})

	if err := b.DepRm("a", "b"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.Task("a").Deps, ","); got != "c" {
		t.Errorf("deps = %q, want c", got)
	}
	if b.Task("a").Updated.IsZero() {
		t.Error("DepRm must stamp Updated")
	}
	if err := b.DepRm("a", "b"); err == nil {
		t.Error("removing an absent dep must refuse — the UI only offers rows that exist")
	}
	if err := b.DepRm("ghost", "b"); err == nil {
		t.Error("removing from an unknown task must refuse")
	}

	// The graph rebuilt after the removal is what unblocks the card: a was
	// waiting on open b, and c alone is done.
	g := NewGraph(b)
	if got := g.BlockedBy("a"); len(got) != 0 {
		t.Errorf("after dropping the open dep, a is unblocked; BlockedBy = %v", got)
	}
	if !g.Actionable("a") {
		t.Error("a sits in ready with every dep done — actionable")
	}
}

func advCyclicBoard() *Board {
	return NewBoard([]*Task{
		{ID: "a", Title: "A", Status: "ready", Priority: 10, Deps: []string{"b"}},
		{ID: "b", Title: "B", Status: "ready", Priority: 20, Deps: []string{"c"}},
		{ID: "c", Title: "C", Status: "ready", Priority: 30, Deps: []string{"a"}},
		{ID: "s", Title: "S", Status: "ready", Priority: 40, Deps: []string{"s"}},
	})
}

func TestAdvDepCycleIsSurvivable(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("panic on a cyclic dep graph: %v", r)
			}
		}()
		b := advCyclicBoard()
		g := NewGraph(b)
		for _, id := range []string{"a", "b", "c", "s"} {
			_ = g.Actionable(id)
			_ = g.BlockedBy(id)
			_ = g.TreeOf(id, DirBlockedBy, 4)
			_ = g.TreeOf(id, DirBlocks, 4)
		}
	}()
	<-done
}

// A self-dep must block: `s` depends on `s`, which is not done, so `s` can
// never be actionable.
func TestAdvSelfDepBlocks(t *testing.T) {
	g := NewGraph(advCyclicBoard())
	if g.Actionable("s") {
		t.Error("a task that depends on itself is reported actionable")
	}
	if len(g.BlockedBy("s")) == 0 {
		t.Error("a self-dep is not counted as a blocker")
	}
}

// `furrow next` leaves out a task whose start is still ahead, unless its lane
// ignores starts: one already in progress was started, whatever the date says.
func TestActionableWaitsForTheStart(t *testing.T) {
	now := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	defer SetClock(func() time.Time { return now }, nil)()
	ahead, past := now.Add(time.Hour), now.Add(-time.Hour)
	b := NewBoard([]*Task{
		{ID: "ahead", Status: "ready", Start: ahead},
		{ID: "past", Status: "ready", Start: past},
		{ID: "today", Status: "ready", Start: now},
		{ID: "wip", Status: "in-progress", Start: ahead},
		{ID: "odd", Status: "no-such-lane", Start: ahead},
	})
	g := NewGraph(b)
	for id, want := range map[string][2]bool{ // {StartAhead, Actionable}
		"ahead": {true, false}, "past": {false, true}, "today": {false, true},
		"wip": {false, true}, "odd": {true, false}, "nope": {false, false},
	} {
		if got := [2]bool{g.StartAhead(id), g.Actionable(id)}; got != want {
			t.Errorf("%s: {ahead, actionable} = %v, want %v", id, got, want)
		}
	}
}
