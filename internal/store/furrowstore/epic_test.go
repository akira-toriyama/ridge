package furrowstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/akira-toriyama/ridge/internal/board"
	"github.com/akira-toriyama/ridge/internal/ui"
)

// Contract tests for the epic write family: a real furrow binary against a
// throwaway store, like the rest of the suite. They pin the argv facts the
// adapter composes, each of which was measured against the release
// .github/workflows/build.yml installs for the contract job — v4.0.0
// originally, re-measured as the pin moved, and on a v12 build for v12. Every one
// of them is a spelling furrow refuses if it is composed the other way, and none
// of them is visible from ridge's own tests.

// labEpic creates a box and returns its id. It has no repo yet: a box has the
// repos its tasks name (labMember).
func labEpic(t *testing.T, dir, title string) string {
	t.Helper()
	out := lab(t, dir, "furrow", "epic", "add", title, "--json")
	var row addRow
	if err := json.Unmarshal(out, &row); err != nil || row.ID == "" {
		t.Fatalf("epic add %q: undecodable %q (%v)", title, out, err)
	}
	return row.ID
}

// labMember files an unfinished task under the box, which is what makes the box
// use lab/lab (labAdd's repo).
func labMember(t *testing.T, dir, epic string) string {
	t.Helper()
	return labAdd(t, dir, "箱の仕事", "-e", epic, "--lane", "backlog")
}

// wantKind asserts furrow refused with a specific error kind. The kind is the
// documented branch key (`furrow vocab error-kinds`); asserting only "err !=
// nil" lets a test pass on the WRONG refusal.
func wantKind(t *testing.T, err error, kind string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want a %s refusal, got nil", kind)
	}
	var fe *furrowError
	if !errors.As(err, &fe) {
		t.Fatalf("want a %s refusal, got a non-envelope error: %v", kind, err)
	}
	if fe.Kind != kind {
		t.Errorf("refusal kind = %q, want %q (%v)", fe.Kind, kind, err)
	}
}

// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicAddAndSetRoundTrip(t *testing.T) {
	p, dir := newLabProvider(t)
	labAdd(t, dir, "種タスク") // seeds lab/lab as a known repo
	// furrow writes only a meta key the board defines, as the type it gives it.
	for key, typ := range map[string]string{"origin": "string", "zzz": "string", "days": "number"} {
		lab(t, dir, "furrow", "config", "set", "meta."+key+".type", typ)
	}

	// `epic add --json` answers ONE object shaped like an `epic ls` row (minus
	// progress/stuck), and a leading dash in the title needs `--` exactly as
	// `add` does.
	const dashTitle = "-r は flag ではなく箱の名前"
	id, err := p.EpicAdd(dashTitle, board.EpicAddOptions{
		Goal: "最初のゴール", Labels: []string{"tui"},
	})
	if err != nil {
		t.Fatalf("epic add %q: %v", dashTitle, err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	got := p.Board().Epic(id)
	if got == nil {
		t.Fatalf("%s is not on the board after the add", id)
	}
	if got.Title != dashTitle {
		t.Errorf("title landed as %q, want %q", got.Title, dashTitle)
	}
	if got.Goal != "最初のゴール" || !contains(got.Labels, "tui") {
		t.Errorf("add options did not map: %+v", got)
	}
	if !got.Lane.Default || got.Lane.Active {
		t.Errorf("a new box is in %+v, want the board's default epic lane — opening one is a separate act", got.Lane)
	}
	if len(got.SlotRepos)+len(got.Repos) != 0 {
		t.Errorf("a box with no task has repos %v / %v, want none", got.SlotRepos, got.Repos)
	}

	// One `epic set` carries the whole patch.
	title, goal := "改名した箱", ""
	if err := p.EpicSet(id, board.EpicPatch{
		Title: &title, Goal: &goal,
		AddLabels: []string{"box"}, RmLabels: []string{"tui"},
		SetMeta: map[string]string{"origin": "contract", "zzz": "last", "days": "1.5"},
	}); err != nil {
		t.Fatalf("epic set: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	got = p.Board().Epic(id)
	switch {
	case got.Title != title:
		t.Errorf("title = %q, want %q", got.Title, title)
	case got.Goal != "":
		t.Errorf(`goal = %q, want "" — --clear-goal is furrow's clear`, got.Goal)
	case !contains(got.Labels, "box") || contains(got.Labels, "tui"):
		t.Errorf("labels = %v, want [box]", got.Labels)
	case !maps.Equal(got.Meta, map[string]string{"origin": "contract", "zzz": "last", "days": "1.5"}):
		t.Errorf("meta = %v, want origin=contract zzz=last days=1.5", got.Meta)
	}

	// A key the board does not define is furrow's refusal, and its message is
	// what the overlay shows: it names the keys there are.
	err = p.EpicSet(id, board.EpicPatch{SetMeta: map[string]string{"orign": "x"}})
	wantKind(t, err, "validation")
	if !strings.Contains(err.Error(), "days, origin, zzz") {
		t.Errorf("the refusal must name the board's keys: %v", err)
	}

	// --rm-meta takes the KEY, not k=v.
	if err := p.EpicSet(id, board.EpicPatch{RmMeta: []string{"zzz"}}); err != nil {
		t.Fatalf("epic set --rm-meta: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, still := p.Board().Epic(id).Meta["zzz"]; still {
		t.Error("--rm-meta left the key behind")
	}

	// An empty patch never reaches furrow: `epic set` with no change flag is
	// exit 2, so a no-op gesture would report a store error.
	if err := p.EpicSet(id, board.EpicPatch{}); err == nil {
		t.Error("an empty patch must be refused before it is sent")
	}
	// An empty title is furrow's refusal, and unlike --goal it has no clearing
	// meaning.
	empty := ""
	if err := p.EpicSet(id, board.EpicPatch{Title: &empty}); err == nil {
		t.Error(`--title "" must refuse; only the goal has a clear (--clear-goal)`)
	}
}

// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicMoveHoldsTheLimitPerRepo(t *testing.T) {
	p, dir := newLabProvider(t)
	reload := func() *board.Board {
		t.Helper()
		if err := p.Reload(); err != nil {
			t.Fatal(err)
		}
		return p.Board()
	}
	reload()
	limit := p.Board().EpicRules().MaxActivePerRepo
	if limit < 1 {
		t.Fatalf("premise: a fresh store has a limit, got %d", limit)
	}
	active := roleLane(t, p.Board(), func(l board.EpicLane) bool { return l.Active })
	open := roleLane(t, p.Board(), func(l board.EpicLane) bool { return l.Default })

	// As many boxes as the limit allows, then one more.
	const reason = "- contract: 誰が頼んだかの記録" // the dash must not read as a flag
	var boxes []string
	for i := range limit + 1 {
		id := labEpic(t, dir, fmt.Sprintf("箱 %d", i))
		labMember(t, dir, id)
		boxes = append(boxes, id)
	}
	last := boxes[limit]
	for _, id := range boxes[:limit] {
		if _, err := p.EpicMove(id, active, reason); err != nil {
			t.Fatalf("move %s to %s: %v", id, active, err)
		}
	}
	b := reload()
	for _, id := range boxes[:limit] {
		if e := b.Epic(id); !e.Lane.Active || !contains(e.SlotRepos, "lab/lab") || !contains(e.Repos, "lab/lab") {
			t.Fatalf("%s after the move: %+v, want it active and using lab/lab", id, e)
		}
	}

	// --note is the whole point of collecting one: it ends the line furrow
	// leaves in the box's own body, which is what keeps a move visible to the
	// next session.
	if body := b.Epic(boxes[0]).Body; !strings.Contains(body, open+" → "+active+" — "+reason) {
		t.Errorf("the move and its reason are not in the box's body:\n%s", body)
	}

	// The rule ridge must never present as a toggle: one box past the limit is
	// REFUSED, not swapped in. The KIND matters — the overlay's precondition
	// line exists to predict exactly this one, so the two must agree.
	if repo, holders := b.ActiveClash(last); repo != "lab/lab" || len(holders) != limit {
		t.Errorf("ActiveClash(%s) = %q %v, want lab/lab held by %v", last, repo, holders, boxes[:limit])
	}
	_, err := p.EpicMove(last, active, "")
	wantKind(t, err, "epic-active-clash")
	b = reload()
	if e := b.Epic(last); e.Lane.Active {
		t.Error("the refused move landed anyway")
	}
	for _, id := range boxes[:limit] {
		if !b.Epic(id).Lane.Active {
			t.Errorf("the refused move took %s's place", id)
		}
	}

	// A box with no task uses no repo, so no limit stops it.
	bare := labEpic(t, dir, "task を持たない箱")
	if _, err := p.EpicMove(bare, active, ""); err != nil {
		t.Errorf("a box using no repo: %v", err)
	}
	if _, err := p.EpicMove(bare, "no-such-lane", ""); err == nil {
		t.Error("an unknown lane was accepted")
	} else {
		wantKind(t, err, "unknown-lane")
	}

	// Leaving the active lane frees the slot. The answer names the box to return
	// to, the last one that left before it: none on the first departure.
	first, err := p.EpicMove(boxes[0], open, "")
	if err != nil {
		t.Fatalf("move %s back: %v", boxes[0], err)
	}
	if first.Previous.ID != "" || first.LeftOpen != nil {
		t.Errorf("report = %+v, want nothing to return to and nothing disclosed", first)
	}
	if _, err := p.EpicMove(last, active, ""); err != nil {
		t.Fatalf("the slot was not freed: %v", err)
	}
	second, err := p.EpicMove(last, open, "")
	if err != nil {
		t.Fatal(err)
	}
	if second.Previous.ID != boxes[0] {
		t.Errorf("previous = %+v, want %s", second.Previous, boxes[0])
	}
}

// roleLane is the name of the board's epic lane that has the role.
func roleLane(t *testing.T, b *board.Board, has func(board.EpicLane) bool) string {
	t.Helper()
	for _, l := range b.EpicLanes() {
		if has(l) {
			return l.Name
		}
	}
	t.Fatalf("no epic lane has the role: %+v", b.EpicLanes())
	return ""
}

// The names of the epic lanes are the board's own. On a board that renamed
// every one of them — and gave the word `active` to the lane where finished
// boxes go — the box still opens, comes back and closes.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicLanesAreReadByRole(t *testing.T) {
	p, dir := newLabProvider(t)
	renameEpicLanes(t, dir)
	id := labEpic(t, dir, "名前の違う棚の箱")
	labMember(t, dir, id)
	reload := func() *board.EpicInfo {
		t.Helper()
		if err := p.Reload(); err != nil {
			t.Fatal(err)
		}
		return p.Board().Epic(id)
	}
	if e := reload(); e.Lane != (board.EpicLane{Name: "あとで", Default: true}) {
		t.Fatalf("a new box is in %+v, want the default lane あとで", e.Lane)
	}
	var names []string
	for _, l := range p.Board().EpicLanes() {
		names = append(names, l.Name)
	}
	if got := strings.Join(names, " "); got != "いま 次 あとで 常設 active 見送り" {
		t.Errorf("lanes = %s, want the board's own order", got)
	}
	if _, err := p.EpicMove(id, "いま", ""); err != nil {
		t.Fatal(err)
	}
	if e := reload(); !e.Lane.Active || e.Lane.Closed {
		t.Errorf("in いま the box reads %+v, want active", e.Lane)
	}
	if _, err := p.EpicMove(id, "次", ""); err != nil {
		t.Fatal(err)
	}
	if e := reload(); e.Lane != (board.EpicLane{Name: "次"}) {
		t.Errorf("in 次 the box reads %+v, want a lane with no role", e.Lane)
	}
	if _, err := p.EpicDone(id); err != nil {
		t.Fatal(err)
	}
	if e := reload(); e.Lane != (board.EpicLane{Name: "active", Done: true, Closed: true}) || e.ClosedAt.IsZero() {
		t.Errorf("done left the box in %+v (closed %v), want the done lane", e.Lane, e.ClosedAt)
	}
	if n := len(p.Board().Epics()); n != 0 {
		t.Errorf("%d open box(es), want none: the lane called active is a closed one", n)
	}
}

// The whole road through the program: the keys a user presses to open a box for
// work and to bring it back, against the real store, on a board with furrow's
// own epic lanes and on one that renamed them all.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractProgramMovesABoxToActiveAndBack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{
		{"furrow's lanes", func(*testing.T, string) {}},
		{"renamed lanes", renameEpicLanes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, dir := newLabProvider(t)
			tc.prepare(t, dir)
			id := labEpic(t, dir, "動かす箱")
			labMember(t, dir, id)
			if err := p.Reload(); err != nil {
				t.Fatal(err)
			}
			// The overview's one box, its overlay, the lane row, then the walk
			// from the lane the box is in to the one wanted, ⏎, the reason, ⏎.
			move := func(has func(board.EpicLane) bool, reason string) {
				t.Helper()
				from, to := 0, 0
				for i, l := range p.Board().EpicLanes() {
					if l.Name == p.Board().Epic(id).Lane.Name {
						from = i
					}
					if has(l) {
						to = i
					}
				}
				walk := strings.Repeat("j", max(0, to-from)) + strings.Repeat("k", max(0, from-to))
				in := strings.NewReader("Emjj\r" + walk + "\r" + reason + "\r\x03")
				var out bytes.Buffer
				if _, err := tea.NewProgram(ui.New(p, ui.Options{}),
					tea.WithInput(in), tea.WithOutput(&out),
					tea.WithoutSignals(), tea.WithWindowSize(240, 50),
				).Run(); err != nil {
					t.Fatalf("program: %v", err)
				}
				if err := p.Reload(); err != nil {
					t.Fatal(err)
				}
			}
			move(func(l board.EpicLane) bool { return l.Active }, "opened")
			e := p.Board().Epic(id)
			if !e.Lane.Active || !strings.Contains(e.Body, " → "+e.Lane.Name+" — opened") {
				t.Fatalf("after the move the box is in %+v, record %q", e.Lane, e.Body)
			}
			move(func(l board.EpicLane) bool { return l.Default }, "parked")
			if e := p.Board().Epic(id); !e.Lane.Default || !strings.Contains(e.Body, " → "+e.Lane.Name+" — parked") {
				t.Fatalf("after the way back the box is in %+v, record %q", e.Lane, e.Body)
			}
		})
	}
}

// renameEpicLanes gives the throwaway store epic lanes none of which has the
// name ridge's fixture uses, except one that has it in another role.
func renameEpicLanes(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, ".furrow", "config.toml")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the test's own tempdir
	if err != nil {
		t.Fatal(err)
	}
	head, rest, found := strings.Cut(string(raw), "\n[epic.lanes]\n")
	_, tail, closed := strings.Cut(rest, "\n[archive]\n")
	if !found || !closed {
		t.Fatalf("premise: a fresh store's config has [epic.lanes], then [archive]:\n%s", raw)
	}
	cfg := head + `
[epic.lanes]
order = ["いま", "次", "あとで", "常設", "active", "見送り"]
default = "あとで"
active = "いま"
standing = "常設"
done = "active"
closed = ["active", "見送り"]

[archive]
` + tail
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil { //nolint:gosec // G703: the test's own tempdir
		t.Fatal(err)
	}
}

// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicDepAddAndRm(t *testing.T) {
	p, dir := newLabProvider(t)
	labAdd(t, dir, "種タスク")
	waiter := labEpic(t, dir, "あとで開く箱")
	blocker := labEpic(t, dir, "先に閉じる箱")

	if err := p.EpicDepAdd(waiter, blocker); err != nil {
		t.Fatalf("epic set --add-dep: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	e := p.Board().Epic(waiter)
	if e == nil || len(e.Deps) != 1 || e.Deps[0] != blocker {
		t.Fatalf("deps = %+v, want [%s]", e, blocker)
	}
	if len(e.OpenDeps) != 1 || e.OpenDeps[0] != blocker {
		t.Errorf("OpenDeps = %v, want [%s] — furrow derives it, ridge never recomputes", e.OpenDeps, blocker)
	}

	// Acyclic is furrow's rule, and it is the reason the overlay can offer a
	// free-text dep add without a local cycle check.
	if err := p.EpicDepAdd(blocker, waiter); err == nil {
		t.Error("the cycle-closing epic dep was accepted; furrow must refuse it")
	}

	// A dep REF is user free text (furrow resolves an id, a unique prefix or a
	// unique title substring), so it rides as one `--add-dep=<ref>` token.
	// Split in two, a dash-leading ref would be parsed as a flag of its own
	// instead of a refusal naming the ref.
	if err := p.EpicDepAdd(waiter, "--rm"); err == nil {
		t.Error("a dash-leading dep ref was accepted")
	} else {
		wantKind(t, err, "epic-not-found")
	}

	if err := p.EpicDepRm(waiter, blocker); err != nil {
		t.Fatalf("epic set --rm-dep: %v", err)
	}
	// Removing an edge that is not there is a no-op since furrow v11, as
	// adding one already there is: `epic set`'s list grammar.
	if err := p.EpicDepRm(waiter, blocker); err != nil {
		t.Errorf("removing an absent epic dep is a no-op in v11, got %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if e := p.Board().Epic(waiter); len(e.Deps) != 0 {
		t.Errorf("deps = %v, want none after the rm", e.Deps)
	}
}

// The close and the way back against the real CLI.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicDoneAndTheWayBack(t *testing.T) {
	p, dir := newLabProvider(t)
	id := labEpic(t, dir, "閉じたり開いたりする箱")
	labMember(t, dir, id)
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	active := roleLane(t, p.Board(), func(l board.EpicLane) bool { return l.Active })
	open := roleLane(t, p.Board(), func(l board.EpicLane) bool { return l.Default })
	if _, err := p.EpicMove(id, active, "契約テスト"); err != nil {
		t.Fatalf("move to %s: %v", active, err)
	}

	if _, err := p.EpicDone(id); err != nil {
		t.Fatalf("epic done: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	box := p.Board().Epic(id)
	if box == nil || !box.Lane.Done || !box.Lane.Closed || box.ClosedAt.IsZero() {
		t.Fatalf("a closed box must reach the snapshot in the done lane WITH its stamp: %+v", box)
	}
	for _, e := range p.Board().Epics() {
		if e.ID == id {
			t.Error("a closed box must stay out of the default population")
		}
	}
	// Closing a closed box again changes nothing and is not a refusal.
	if _, err := p.EpicDone(id); err != nil {
		t.Errorf("a second epic done: %v, want exit 0", err)
	}

	// The other closed lanes disclose what a close leaves open as `epic done`
	// does.
	dropped := roleLane(t, p.Board(), func(l board.EpicLane) bool { return l.Closed && !l.Done })
	other := labEpic(t, dir, "見送る箱")
	left := labMember(t, dir, other)
	res, err := p.EpicMove(other, dropped, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.LeftOpen) != 1 || res.LeftOpen[0].ID != left {
		t.Errorf("left open = %+v, want %s", res.LeftOpen, left)
	}

	// Between two closed lanes nothing closes, so nothing is disclosed.
	if res, err = p.EpicMove(id, dropped, ""); err != nil {
		t.Fatal(err)
	}
	if res.LeftOpen != nil {
		t.Errorf("a move between closed lanes disclosed %+v", res.LeftOpen)
	}

	if _, err := p.EpicMove(id, open, ""); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	box = p.Board().Epic(id)
	if box == nil || box.Lane.Closed || !box.ClosedAt.IsZero() {
		t.Fatalf("an open box must carry no stamp: %+v", box)
	}
	if box.Lane.Name != open {
		t.Errorf("lane = %s, want %s and no other", box.Lane.Name, open)
	}
	back := false
	for _, e := range p.Board().Epics() {
		back = back || e.ID == id
	}
	if !back {
		t.Error("a reopened box must return to the default population")
	}
}

// The decode must keep null and [] apart (board.EpicMoveReport.LeftOpen says why)
// and map every row field.
func TestEpicDoneEnvelopeKeepsNullAndEmptyOpenMembersApart(t *testing.T) {
	decode := func(raw string) epicEnvelope {
		var env epicEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return env
	}
	if got := decode(`{"changed":["closed"],"open_members":null,"previous":null}`).leftOpen(); got != nil {
		t.Errorf("null must decode to a nil slice, got %#v", got)
	}
	if got := decode(`{"changed":["closed"],"open_members":[],"previous":null}`).leftOpen(); got == nil || len(got) != 0 {
		t.Errorf("[] must decode to an empty NON-nil slice, got %#v", got)
	}
	// A v11 reply (furrow `v11` ee510e4, ids renamed), `previous` filled in.
	some := decode(`{"changed":["closed"],"open_members":[{"id":"t-b","title":"毎週","lane":"inbox","repeat":"FREQ=WEEKLY"},{"id":"t-a","title":"残る","lane":"backlog","repeat":""}],"previous":{"id":"e-p","title":"前の箱"}}`)
	want := []board.EpicOpenMember{{ID: "t-b", Title: "毎週", Status: "inbox", Repeat: "FREQ=WEEKLY"}, {ID: "t-a", Title: "残る", Status: "backlog"}}
	if got := some.leftOpen(); !slices.Equal(got, want) {
		t.Errorf("leftOpen = %+v, want %+v", got, want)
	}
	if got := some.previous(); got != (board.EpicPrevious{ID: "e-p", Title: "前の箱"}) {
		t.Errorf("previous = %+v", got)
	}
}

// The adapter's reading of the epic vocabulary, over a board no furrow default
// would write: roles come from the epic_* keys, one lane may hold two, and a
// board without a standing lane answers "", which must not mark the lane-less.
func TestEpicRulesComeFromTheRoleKeys(t *testing.T) {
	var cfg boardJSON
	if err := json.Unmarshal([]byte(`{"epic_lanes":["いま","active","やめた"],"epic_default_lane":"active","epic_active_lane":"いま","epic_standing_lane":"","epic_done_lane":"やめた","epic_closed_lanes":["やめた"],"epic_max_active_per_repo":0}`), &cfg); err != nil {
		t.Fatal(err)
	}
	rules := epicRulesFrom(cfg)
	want := []board.EpicLane{
		{Name: "いま", Active: true}, {Name: "active", Default: true}, {Name: "やめた", Done: true, Closed: true},
	}
	if !slices.Equal(rules.Lanes, want) || rules.MaxActivePerRepo != 0 {
		t.Errorf("rules = %+v, want %+v and no limit", rules, want)
	}
	// A lane the board does not configure keeps its name and has no role.
	if got := (epicJSON{ID: "e-x", Lane: "standing"}).toEpicInfo(rules).Lane; got != (board.EpicLane{Name: "standing"}) {
		t.Errorf("an unconfigured lane = %+v, want the bare name", got)
	}
}

// A board gives each meta key a JSON type, and one value that is not a string
// once failed the decode of every epic row, which left ridge with no board at
// all. Each type reads as the text `--meta key=<text>` takes.
func TestEpicMetaReadsEveryTypeABoardCanDefine(t *testing.T) {
	var rows []epicJSON
	if err := json.Unmarshal([]byte(`[{"id":"e-x","meta":{
		"text":"会議 \"A\"","digits":"3","number":1.5,"flag":true,
		"list":["日本", "<b>"],"object":{
			"a": [1, 2]
		}}},{"id":"e-y","meta":{}}]`), &rows); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"text": `会議 "A"`, "digits": "3", "number": "1.5", "flag": "true",
		"list": `["日本","<b>"]`, "object": `{"a":[1,2]}`,
	}
	if got := rows[0].toEpicInfo(board.EpicRules{}).Meta; !maps.Equal(got, want) {
		t.Errorf("meta = %q, want %q", got, want)
	}
	if got := rows[1].toEpicInfo(board.EpicRules{}).Meta; len(got) != 0 {
		t.Errorf("meta = %q, want none", got)
	}
}

// The waiting state against the real CLI (furrow #321, in the v6.0.0 pin):
// `epic ls --json` carries waiting {until, task} once no member is open and a
// member parked in a due-tracked lane has a due still ahead — the `waiting`
// lane on the shipped config, where icebox sits in [due].ignore_lanes and
// counts for nothing, and "ahead" is the instant, not the day. ridge copies
// the pair and never re-derives it; the four boxes seed the rule's every part,
// and a fifth waits on a start.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicWaitingReachesTheSnapshot(t *testing.T) {
	p, dir := newLabProvider(t)
	waits := labEpic(t, dir, "熟成を待つ箱")
	fin := labAdd(t, dir, "仕込んだ一枚", "-e", waits)
	lab(t, dir, "furrow", "done", fin)
	parked := labAdd(t, dir, "天地返しの一枚", "-e", waits, "--due", "2027-03-31")
	lab(t, dir, "furrow", "set", parked, "--lane", "waiting")

	iced := labEpic(t, dir, "icebox に due を置いた箱")
	cold := labAdd(t, dir, "凍った一枚", "-e", iced, "--due", "2027-03-31")
	lab(t, dir, "furrow", "set", cold, "--lane", "icebox")

	busy := labEpic(t, dir, "まだ開いている箱")
	labAdd(t, dir, "残る一枚", "-e", busy, "--lane", "backlog")
	late := labAdd(t, dir, "待つ一枚", "-e", busy, "--due", "2027-03-31")
	lab(t, dir, "furrow", "set", late, "--lane", "waiting")

	past := labEpic(t, dir, "due が過ぎた箱")
	gone := labAdd(t, dir, "過ぎた一枚", "-e", past, "--due", "2020-01-31")
	lab(t, dir, "furrow", "set", gone, "--lane", "waiting")

	begins := labEpic(t, dir, "着手日を待つ箱")
	later := labAdd(t, dir, "まだ始められない一枚", "-e", begins, "--lane", "backlog", "--start", "2027-03-31")

	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	b := p.Board()
	if x, tk := b.Epic(begins), b.Task(later); x == nil || x.WaitTask != later || !x.WaitUntil.Equal(tk.Start) || tk.Start.IsZero() {
		t.Errorf("%s must wait on %s until its start: %+v", begins, later, x)
	}
	e := b.Epic(waits)
	if e == nil || e.WaitTask != parked || e.WaitUntil.IsZero() {
		t.Fatalf("%s must reach the snapshot waiting on %s: %+v", waits, parked, e)
	}
	if tk := b.Task(parked); tk == nil || !tk.Due.Equal(e.WaitUntil) {
		t.Errorf("WaitUntil = %v, want the parked member's own due (%+v)", e.WaitUntil, tk)
	}
	if e.Stuck {
		t.Errorf("%s is waiting and must not also be stuck", waits)
	}
	for _, id := range []string{iced, busy, past} {
		if x := b.Epic(id); x == nil || !x.WaitUntil.IsZero() || x.WaitTask != "" {
			t.Errorf("%s must not wait (%+v): icebox is due-ignored on the shipped config, open work outranks a parked due, and an arrived due is nothing to wait for", id, x)
		}
	}
}

// The disclosure against the real CLI (furrow #338): open_members is the
// members in a NON-terminal lane — a parked (icebox / waiting) member and a
// done one predate the close and are not left behind — in furrow's read order
// (lane, priority, id), with the repeat rule on the wire ("" for a member that
// does not recur). The set ridge's gate counts BEFORE the close
// (Board.OpenMembers) must be the same set, and a box with nothing left
// answers [], not null.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicDoneDisclosesTheMembersLeftOpen(t *testing.T) {
	p, dir := newLabProvider(t)
	id := labEpic(t, dir, "開いたまま閉じる箱")
	open := labAdd(t, dir, "残る一枚", "-e", id, "--lane", "backlog")
	wip := labAdd(t, dir, "進行中の一枚", "-e", id, "--lane", "in-progress")
	recur := labAdd(t, dir, "毎週の一枚", "-e", id, "--repeat", "weekly", "--due", "2026-10-02")
	labAdd(t, dir, "凍った一枚", "-e", id, "--lane", "icebox")
	parked := labAdd(t, dir, "待つ一枚", "-e", id)
	lab(t, dir, "furrow", "set", parked, "--lane", "waiting")
	fin := labAdd(t, dir, "済んだ一枚", "-e", id)
	lab(t, dir, "furrow", "done", fin)
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	b := p.Board()
	for _, lane := range []string{"waiting", "done", "icebox"} {
		if l := b.Lane(lane); l == nil || !l.Terminal {
			t.Errorf("lane %s must be terminal on a default store, got %+v", lane, l)
		}
	}
	gate := []string{}
	for _, tk := range b.OpenMembers(id) {
		gate = append(gate, tk.ID)
	}
	slices.Sort(gate)

	res, err := p.EpicDone(id)
	if err != nil {
		t.Fatalf("epic done: %v", err)
	}
	got := make([]string, 0, len(res.LeftOpen))
	for _, m := range res.LeftOpen {
		got = append(got, m.ID+":"+m.Status)
	}
	// inbox (the recurring one lands in the default lane) < backlog < in-progress.
	want := []string{recur + ":inbox", open + ":backlog", wip + ":in-progress"}
	if !slices.Equal(got, want) {
		t.Errorf("open_members = %v, want %v — the parked and done members predate the close", got, want)
	}
	disclosed := []string{}
	for _, m := range res.LeftOpen {
		disclosed = append(disclosed, m.ID)
		if (m.Repeat != "") != (m.ID == recur) {
			t.Errorf("%s repeat = %q; only %s recurs", m.ID, m.Repeat, recur)
		}
	}
	slices.Sort(disclosed)
	if !slices.Equal(gate, disclosed) {
		t.Errorf("the gate counted %v but furrow disclosed %v — the two sets must be one", gate, disclosed)
	}

	empty := labEpic(t, dir, "空の箱")
	res, err = p.EpicDone(empty)
	if err != nil {
		t.Fatalf("epic done on an empty box: %v", err)
	}
	if res.LeftOpen == nil || len(res.LeftOpen) != 0 {
		t.Errorf("an empty box must answer [] (none), got %#v — nil is reserved for an unreadable board", res.LeftOpen)
	}
}

// The box's record against the real CLI: the body is bodies/<e-id>.md (the
// row names no path since furrow v11) and `epic ls --json` carries the clock; note / edit --body take the box id as they take a task's,
// and the re-read shows the paragraph and the replacement.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractEpicBodyAndNoteRoundTrip(t *testing.T) {
	p, dir := newLabProvider(t)
	box := labEpic(t, dir, "記録を持つ箱")
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	e := p.Board().Epic(box)
	if e == nil || e.Updated.IsZero() {
		t.Fatalf("a fresh box carries updated: %+v", e)
	}
	if err := p.PersistNote(box, "進捗を一段落"); err != nil {
		t.Fatalf("note on a box: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	e = p.Board().Epic(box)
	if !strings.Contains(e.Body, "進捗を一段落") {
		t.Errorf("the re-read must carry the appended paragraph: %q", e.Body)
	}
	if err := p.PersistBody(box, "# 箱\n\n置き換えた本文\n"); err != nil {
		t.Fatalf("edit --body on a box: %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	e = p.Board().Epic(box)
	if e.Body != "# 箱\n\n置き換えた本文\n" {
		t.Errorf("the re-read must carry the replacement: %q", e.Body)
	}
}
