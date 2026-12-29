package board

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The read is `epic ls --all`, so a Board carries both populations and the
// split is the contract: Epics() is what a surface OFFERS, EpicsAll() is what
// it can RESOLVE. Everything below is one of those two sentences.
func epicBoard() *Board {
	return NewBoard(nil,
		EpicInfo{ID: "e-open1", Title: "開いている箱"},
		EpicInfo{ID: "e-shut", Title: "閉じた箱", Lane: FixtureEpicLane("achieved"), ClosedAt: time.Date(2026, 7, 15, 9, 12, 7, 0, time.UTC)},
		EpicInfo{ID: "e-open2", Title: "もう一つ開いている箱"},
	)
}

func TestEpicsIsTheOpenPopulationAndEpicsAllIsEverything(t *testing.T) {
	b := epicBoard()

	if got := len(b.EpicsAll()); got != 3 {
		t.Errorf("EpicsAll() = %d boxes, want all 3", got)
	}
	open := b.Epics()
	if len(open) != 2 || open[0].ID != "e-open1" || open[1].ID != "e-open2" {
		t.Errorf("Epics() = %v, want the two open boxes in furrow's order", epicIDs(open))
	}
	// Order is furrow's, and Epics() keeps it rather than re-sorting.
	if all := b.EpicsAll(); all[1].ID != "e-shut" {
		t.Errorf("EpicsAll() reordered the read: %v", epicIDs(all))
	}
}

// The reason Epics() must stay the narrow one, stated as a test because the
// compiler cannot state it: the task edit overlay picks a box to file under by
// INDEXING this slice, so a closed box admitted here would both offer a
// finished box as a destination and shift every id after it.
func TestClosedBoxesNeverReachTheIndexedPopulation(t *testing.T) {
	b := epicBoard()
	for i, e := range b.Epics() {
		if e.Lane.Closed {
			t.Errorf("Epics()[%d] = %s is closed", i, e.ID)
		}
	}
}

// Resolution is the other half: a dep or a membership pointing at a closed box
// must come back as that box, not as nil. nil is what made "(closed)" an
// unclaimable state before the --all read.
func TestEpicResolvesClosedBoxesToo(t *testing.T) {
	b := epicBoard()
	e := b.Epic("e-shut")
	if e == nil {
		t.Fatal("a closed box must still resolve by id")
	}
	if !e.Lane.Closed || e.ClosedAt.IsZero() {
		t.Error("the closed lane and its stamp must survive the read")
	}
	if b.Epic("e-nope") != nil {
		t.Error("an id no read serves must stay nil — that is a different state from closed")
	}
}

// Both accessors are built once, not filtered per call: the slice panel
// rebuilds its rows every frame. Two calls must be the same slice, not two
// equal ones.
func TestEpicPopulationsAreBuiltOnce(t *testing.T) {
	b := epicBoard()
	a1, a2 := b.Epics(), b.Epics()
	if len(a1) != len(a2) || (len(a1) > 0 && &a1[0] != &a2[0]) {
		t.Error("Epics() must hand back the same precomputed slice each call")
	}
	c1, c2 := b.EpicsAll(), b.EpicsAll()
	if len(c1) != len(c2) || (len(c1) > 0 && &c1[0] != &c2[0]) {
		t.Error("EpicsAll() must hand back the same precomputed slice each call")
	}
}

func epicIDs(es []EpicInfo) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

// The close gate's count is the set `furrow epic done` discloses as
// open_members — members in a NON-terminal lane — and not Total − Done: a
// member parked in icebox is neither done nor open, and an unlaned status is
// open because furrow's IsTerminal is a lookup in the configured set (t-321c).
func TestOpenMembersIsTheNonTerminalSetAndParkedIsTheRest(t *testing.T) {
	b := NewBoard([]*Task{
		{ID: "t-open", Status: "backlog", Priority: 10, Epic: "e-box"},
		{ID: "t-wip", Status: "in-progress", Priority: 10, Epic: "e-box"},
		{ID: "t-done", Status: "done", Priority: 10, Epic: "e-box"},
		{ID: "t-ice", Status: "icebox", Priority: 10, Epic: "e-box"},
		{ID: "t-odd", Status: "someday", Priority: 10, Epic: "e-box"},
		{ID: "t-else", Status: "backlog", Priority: 10, Epic: "e-else"},
	}, EpicInfo{ID: "e-box", Done: 1, Total: 5}, EpicInfo{ID: "e-else", Total: 1})
	// Compared as sets: the doc promises no order, like Tasks().
	join := func(ts []*Task) string {
		ids := make([]string, len(ts))
		for i, tk := range ts {
			ids[i] = tk.ID
		}
		slices.Sort(ids)
		return strings.Join(ids, ",")
	}
	if got := join(b.OpenMembers("e-box")); got != "t-odd,t-open,t-wip" {
		t.Errorf("OpenMembers = %s, want t-odd,t-open,t-wip — done and icebox are terminal, an unlaned status is not", got)
	}
	if got := join(b.ParkedMembers("e-box")); got != "t-ice" {
		t.Errorf("ParkedMembers = %s, want t-ice — terminal but not done", got)
	}
	// The premise: on this box the old arithmetic and the new set disagree,
	// so a gate still computing Total − Done cannot pass by coincidence.
	if box := b.Epic("e-box"); box.Total-box.Done == len(b.OpenMembers("e-box")) {
		t.Errorf("premise: Total − Done (%d) must differ from the open count", box.Total-box.Done)
	}
	for status, want := range map[string]bool{"done": true, "icebox": true, "ready": false, "someday": false, "": false} {
		if got := b.IsTerminal(status); got != want {
			t.Errorf("IsTerminal(%q) = %t, want %t", status, got, want)
		}
	}
}

// The box's record, the optimistic halves of the two Persist* a box id
// rides (furrow's edit / note take either entity): the same refusals as a
// task's, Updated advanced by both prose writes, and Epics() — a COPY — kept
// in step.
func TestEpicBodyAndNoteApplyAndKeepTheOpenCopyInStep(t *testing.T) {
	b := epicBoard()
	if err := b.SetEpicBody("e-open1", " \n"); err == nil {
		t.Error("an empty replacement must be refused — a body is never cleared")
	}
	if err := b.AppendEpicNote("e-open1", "  "); err == nil {
		t.Error("an empty note must be refused")
	}
	if err := b.AppendEpicNote("e-open1", "-"); err == nil {
		t.Error("a note of `-` is furrow's stdin marker and must be refused")
	}
	if err := b.SetEpicBody("e-nope", "x"); err == nil {
		t.Error("an unknown box must be refused")
	}
	if err := b.SetEpicBody("e-open1", "# 箱\n\n最初の段落"); err != nil {
		t.Fatal(err)
	}
	if err := b.AppendEpicNote("e-open1", "進捗を一段落"); err != nil {
		t.Fatal(err)
	}
	e := b.Epic("e-open1")
	if want := "# 箱\n\n最初の段落\n\n進捗を一段落\n"; e.Body != want {
		t.Errorf("body = %q, want %q", e.Body, want)
	}
	if e.Updated.IsZero() {
		t.Error("the prose writes must stamp Updated")
	}
	for _, open := range b.Epics() {
		if open.ID == "e-open1" && (open.Body != e.Body || !open.Updated.Equal(e.Updated)) {
			t.Errorf("Epics() is a copy and must be re-indexed after a box write: %+v", open)
		}
	}
}

// A box's state is its lane's role. Every name below is one ridge has never
// seen, so an accessor that compared a name would answer wrongly here.
func TestActiveClashReadsRolesAndTheServedLimit(t *testing.T) {
	lanes := map[string]EpicLane{
		"いま":     {Name: "いま", Active: true},
		"あと":     {Name: "あと", Default: true},
		"active": {Name: "active", Closed: true}, // a role ridge must not infer from the word
	}
	at := func(limit int) *Board {
		rules := EpicRules{Lanes: []EpicLane{lanes["いま"], lanes["あと"], lanes["active"]}, MaxActivePerRepo: limit}
		return NewStoreBoard(boardLanes, nil, rules, []EpicInfo{
			{ID: "e-a1", Lane: lanes["いま"], SlotRepos: []string{"o/one", "o/two"}},
			{ID: "e-a2", Lane: lanes["いま"], SlotRepos: []string{"o/two"}},
			// Its tasks are all done: it belongs to o/one and uses no slot of it.
			{ID: "e-a3", Lane: lanes["いま"], Repos: []string{"o/one"}},
			{ID: "e-next", Lane: lanes["あと"], SlotRepos: []string{"o/one", "o/two"}},
			{ID: "e-free", Lane: lanes["あと"], SlotRepos: []string{"o/three"}},
			{ID: "e-bare", Lane: lanes["あと"]},
			{ID: "e-word", Lane: lanes["active"], SlotRepos: []string{"o/three"}},
		}, true, "")
	}
	for _, c := range []struct {
		limit         int
		id, repo, who string
	}{
		{2, "e-next", "o/two", "e-a1,e-a2"}, // o/one has one user left to give
		{1, "e-next", "o/one", "e-a1"},
		{3, "e-next", "", ""},
		{0, "e-next", "", ""}, // no limit
		{1, "e-free", "", ""}, // e-word is not active, whatever its lane is called
		{1, "e-bare", "", ""}, // a box using no repo takes no slot
		{1, "e-a1", "", ""},   // active already
		{1, "e-nope", "", ""},
	} {
		repo, holders := at(c.limit).ActiveClash(c.id)
		if repo != c.repo || strings.Join(holders, ",") != c.who {
			t.Errorf("limit %d, %s: clash = %q %v, want %q %s", c.limit, c.id, repo, holders, c.repo, c.who)
		}
	}
	if open := epicIDs(at(1).Epics()); slices.Contains(open, "e-word") || len(open) != 6 {
		t.Errorf("Epics() = %v, want every box outside the closed lane", open)
	}
}
