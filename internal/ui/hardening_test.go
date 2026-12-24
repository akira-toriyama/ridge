package ui

import (
	"errors"
	"image/color"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/akira-toriyama/ridge/internal/board"
	"github.com/akira-toriyama/ridge/internal/store/memstore"
)

// This file is the regression net for the 2026-08-10 independent review
// (t-74y3): every test here reproduces a confirmed finding and fails on the
// pre-fix code.

func ctrlC() tea.KeyPressMsg { return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl} }

// The checklist persist closure used to re-read the live board at drain time
// — toggling an item and deleting it before the write landed was an index
// panic that killed the whole program (and a -race data race even when the
// index survived). The persist must carry the value captured at gesture time.
func TestChecklistPersistCarriesTheGestureTimeValue(t *testing.T) {
	m, p := scriptedModel(t)
	if !m.selectID("a", false) {
		t.Fatal("could not select a")
	}
	m.enterEdit()
	m.openField(fieldChecklist, m.b.Task("a"))
	m.edit.listIdx = 2 // "three", Done=true → the toggle records done=false

	// Toggle fires the write (inflight), but do NOT run its Cmd yet: the
	// store call has not happened when the next gesture arrives.
	if c := m.editListSelect(m.b.Task("a"), m.editListRows(m.b.Task("a"))); c == nil {
		t.Fatal("the toggle must fire the persist")
	}
	// Delete the same item while the toggle is still in flight. The local
	// checklist shrinks to 2 entries; index 2 no longer exists.
	m.edit.listIdx = 2
	if c := m.onEditListKey(keyMsg("d"), m.b.Task("a")); c != nil {
		t.Fatal("the delete must queue behind the in-flight toggle")
	}

	drainPersists(m, t) // pre-fix: panics with index out of range [2]

	if got := strings.Join(p.calls, ";"); got != "check a[2]=false;checkrm a[2]" {
		t.Errorf("store saw %q, want the gesture-time values", got)
	}
}

// Quick add used to return a bare Cmd, racing the strictly-serial queue with
// a second furrow process — and quitOrFlush could not see it, so quit
// abandoned it mid-write.
func TestQuickAddRidesThePersistQueue(t *testing.T) {
	m, p := scriptedModel(t)

	_, first, err := m.commitMove("a", "ready", "ready", 3)
	if err != nil || first == nil {
		t.Fatal(err)
	}

	m.curLane = 0
	press(m, "a")
	if m.mode != modeAdd {
		t.Fatal("a must open the quick-add modal")
	}
	m.add.input.SetValue("追加タスク")
	if _, c := m.Update(keyMsg("enter")); c != nil {
		t.Fatal("the add must QUEUE behind the in-flight move, not fire its own Cmd")
	}
	if len(m.pending) != 2 {
		t.Fatalf("pending = %d, want the move and the add", len(m.pending))
	}
	if strings.Join(p.calls, ";") != "" {
		t.Fatalf("store saw %v before any Cmd ran", p.calls)
	}

	next := m.onPersistDone(first().(persistDoneMsg))
	if next == nil {
		t.Fatal("draining the move must fire the queued add")
	}
	rec := m.onPersistDone(next().(persistDoneMsg))
	if got := strings.Join(p.calls, ";"); got != "move a;add 追加タスク" {
		t.Errorf("store call order = %q", got)
	}
	if m.selectAfterReload != "t-new" {
		t.Errorf("selectAfterReload = %q, want the store's id for the reconcile to land on", m.selectAfterReload)
	}
	if rec == nil {
		t.Error("the drained queue must reconcile")
	}
}

// Quit while an add is outstanding used to leave immediately: a failed add
// after quit was never reported, a successful one never shown.
func TestQuitWaitsForAQueuedAdd(t *testing.T) {
	m, _ := scriptedModel(t)
	press(m, "a")
	m.add.input.SetValue("さよなら前の一枚")
	_, addCmd := m.Update(keyMsg("enter"))
	if addCmd == nil {
		t.Fatal("an idle queue must fire the add")
	}

	if c := m.quitOrFlush(); c != nil {
		t.Fatal("quit must wait for the outstanding add")
	}
	if !m.quitting {
		t.Fatal("the deferred quit must be recorded")
	}
	if !strings.Contains(m.status, "quitting once") {
		t.Errorf("status = %q — the deferred quit must SAY it is waiting; a silent wait reads as a hang", m.status)
	}

	done := m.onPersistDone(addCmd().(persistDoneMsg))
	if done == nil {
		t.Fatal("the drain must resolve the deferred quit")
	}
	if _, ok := done().(tea.QuitMsg); !ok {
		t.Errorf("after the drain the deferred quit must fire, got %T", done())
	}
}

// Options.Filter was assigned to the model but its verdict Cmd was dropped:
// against a live store the bar showed the text over an unfiltered board,
// forever. The verdict is settled inside New now — one exec, no debounce —
// so the opening views seed on the narrowed cursor on the fixture and the
// live store alike, and nothing is left for Init.
func TestStartupFilterReachesTheLiveStore(t *testing.T) {
	p := newScriptedProvider(scriptedBoard)
	p.qIDs = []string{"a"}
	m := New(p, Options{Filter: "lane:ready"})
	if len(p.queries) != 1 || p.queries[0] != "lane:ready" {
		t.Fatalf("store queries = %v, want the startup filter, asked once inside New", p.queries)
	}
	if m.countVisible() != 1 || !m.qMatched["a"] {
		t.Errorf("visible = %d, qMatched[a]=%v — the startup verdict must filter the board",
			m.countVisible(), m.qMatched["a"])
	}
	if m.startupCmd != nil {
		t.Error("the verdict was left for Init; it must be applied before the first frame")
	}
}

// A verdict computed before an optimistic write must not land while that
// write is queued: it would blink the user's own edit off the board.
func TestFilterVerdictIsDroppedWhileWritesAreInFlight(t *testing.T) {
	m, _ := scriptedModel(t)
	m.applyFilter("lane:ready")
	m.onFilterResult(filterResultMsg{seq: m.qSeq, ids: []string{"a", "b", "c"}})
	if m.countVisible() != 3 {
		t.Fatalf("visible = %d, want 3", m.countVisible())
	}

	if _, c, err := m.commitMove("a", "ready", "ready", 3); err != nil || c == nil {
		t.Fatal(err)
	}
	// This verdict predates the move; same seq, older truth.
	m.onFilterResult(filterResultMsg{seq: m.qSeq, ids: []string{"b", "c"}})
	if !m.qMatched["a"] {
		t.Error("a stale verdict landed over the queued optimistic write")
	}
}

// The board's hit-test (m.lay) describes board geometry only. Clicks and
// releases under a modal overlay, the full help, or another view used to fall
// through to invisible cards — a drag completed under the quick-add modal
// even PERSISTED the move.
func TestMouseIsInertUnderOverlaysAndOtherViews(t *testing.T) {
	m, p := scriptedModel(t)
	c := m.lay.Col("ready")
	if c == nil || len(c.Cards) == 0 {
		t.Fatal("no ready cards laid out")
	}
	card := c.Cards[0]
	click := tea.MouseClickMsg{X: card.X + 2, Y: card.Y + 1, Button: tea.MouseLeft}

	m.enterEdit()
	m.Update(click)
	if m.drag.armed {
		t.Error("a click on the edit overlay must not arm a board drag")
	}
	m.exitEdit()

	press(m, "a")
	m.Update(click)
	if m.drag.armed {
		t.Error("a click under the quick-add modal must not arm a board drag")
	}
	press(m, "esc")

	m.fullHelp = true
	m.Update(click)
	if m.drag.armed {
		t.Error("a click under the full help must not arm a board drag")
	}
	m.fullHelp = false

	m.view = viewTable
	m.Update(click)
	if m.drag.armed {
		t.Error("a click in the table view must not arm a BOARD drag")
	}
	m.view = viewBoard

	// Mid-gesture takeover: the release under an overlay must not commit.
	m.Update(click)
	if !m.drag.armed {
		t.Fatal("a plain board click must arm")
	}
	m.Update(tea.MouseMotionMsg{X: card.X + 12, Y: card.Y + 6, Button: tea.MouseLeft})
	m.fullHelp = true
	m.Update(tea.MouseReleaseMsg{X: card.X + 12, Y: card.Y + 6, Button: tea.MouseLeft})
	if m.drag.armed {
		t.Error("the release under the overlay must reset the drag")
	}
	if len(p.calls) != 0 {
		t.Errorf("store saw %v — a gesture cut by an overlay must not persist", p.calls)
	}
}

// bubbletea's raw mode delivers ctrl+c as an ordinary keystroke; every modal
// text input used to swallow it, leaving Esc as the only (undiscoverable)
// way out.
func TestCtrlCQuitsFromEveryModal(t *testing.T) {
	m, _ := scriptedModel(t)

	assertQuits := func(where string) {
		t.Helper()
		c := m.onKey(ctrlC())
		if c == nil {
			t.Fatalf("%s: ctrl+c produced no Cmd", where)
		}
		if _, ok := c().(tea.QuitMsg); !ok {
			t.Fatalf("%s: ctrl+c produced %T, want quit", where, c())
		}
	}

	press(m, "/")
	assertQuits("filter bar")
	m.mode = modeNormal

	press(m, "a")
	assertQuits("quick-add modal")
	m.mode, m.add = modeNormal, nil

	m.selectID("a", false)
	m.enterEdit()
	assertQuits("edit menu")
	m.openField(fieldTitle, m.b.Task("a"))
	assertQuits("edit text input")
	m.exitEdit()
}

// `r` used to fire a reload concurrently with in-flight writes; the snapshot
// then lost to the guard in onReloadDone and "reloading…" stayed on screen
// forever.
func TestReloadKeyWaitsWhileWritesAreInFlight(t *testing.T) {
	m, _ := scriptedModel(t)
	if _, c, err := m.commitMove("a", "ready", "ready", 3); err != nil || c == nil {
		t.Fatal(err)
	}
	if c := m.onNormalKey(keyMsg("r")); c != nil {
		t.Fatal("r must refuse while a write is in flight")
	}
	if !strings.Contains(m.status, "writes in flight") {
		t.Errorf("status = %q — the refusal must be visible", m.status)
	}
}

// `r` and `R` pressed while a write is in flight are promised for "once they
// land", and the drain keeps the promise: no sync ever ran, and both lines
// stayed on the row after the queue had emptied (t-nqek, on a copy of the
// ridge-test store). R outranks r — a sync re-reads too.
func TestTheDrainPaysAStoreKeyPressedWhileWritesWereInFlight(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []string
		want string
	}{
		{"r", []string{"r"}, "reloaded"},
		{"R", []string{"R"}, "synced"},
		{"r then R", []string{"r", "R"}, "synced"},
		{"R then r", []string{"R", "r"}, "synced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := scriptedModel(t)
			_, write, err := m.commitMove("a", "ready", "ready", 3)
			if err != nil || write == nil {
				t.Fatal(err)
			}
			for _, k := range tc.keys {
				if c := m.onNormalKey(keyMsg(k)); c != nil {
					t.Fatalf("%s must wait for the write", k)
				}
				if !strings.Contains(m.status, "writes in flight") || !strings.Contains(m.status, "once they land") {
					t.Fatalf("status = %q", m.status)
				}
			}
			_, paid := m.Update(write())
			if paid == nil {
				t.Fatal("the drain must hand back the owed read")
			}
			// The promise line is not a landing note: between the drain and
			// the read's landing the row says what is running.
			if m.status != map[string]string{"reloaded": "reloading…", "synced": "syncing…"}[tc.want] {
				t.Errorf("after the drain: status = %q", m.status)
			}
			if tc.want == "synced" && m.onNormalKey(keyMsg("R")) != nil {
				t.Error("a sync the drain started must guard a second R")
			}
			m.Update(paid())
			if m.statusErr || !strings.HasPrefix(m.status, tc.want+" · ") {
				t.Errorf("status = %q (err=%v), want the landing of %q", m.status, m.statusErr, tc.want)
			}
			if m.owed != owedNone || m.syncing {
				t.Errorf("nothing may stay owed or running: owed=%d syncing=%v", m.owed, m.syncing)
			}
		})
	}
}

// The owed read lands BEHIND the write's own landing note — a close's
// repeat line, a box close's disclosure — which is said nowhere else and
// which a labelled landing replaced.
func TestTheOwedReadKeepsTheWritesLandingNote(t *testing.T) {
	m, _ := scriptedModel(t)
	_, write, err := m.commitMove("a", "ready", "ready", 3)
	if err != nil || write == nil {
		t.Fatal(err)
	}
	m.onNormalKey(keyMsg("R"))
	note := "next due 2026-10-08 (t-succ)"
	m.pending[0].note = &note
	_, paid := m.Update(write())
	lead := m.status
	if !strings.Contains(lead, note) {
		t.Fatalf("setup: the write's note must be on the row, got %q", lead)
	}
	m.Update(paid())
	if !strings.HasPrefix(m.status, lead+" · synced · ") {
		t.Errorf("status = %q, want the sync behind %q", m.status, lead)
	}
}

// `R` then `q` while a write is in flight: the quit waits for the owed sync
// and leaves behind it. It once exited with "the sync runs once they land"
// on the last frame and no sync run. A failed sync cancels the quit.
func TestAQuitWaitsForAnOwedSync(t *testing.T) {
	for _, fail := range []bool{false, true} {
		m, p := scriptedModel(t)
		if fail {
			p.syncErr = errors.New("no upstream configured")
		}
		_, write, err := m.commitMove("a", "ready", "ready", 3)
		if err != nil || write == nil {
			t.Fatal(err)
		}
		m.onNormalKey(keyMsg("R"))
		m.quitOrFlush()
		_, paid := m.Update(write())
		if paid == nil || !m.syncing {
			t.Fatalf("fail=%v: the drain must run the owed sync before the quit", fail)
		}
		if _, isQuit := paid().(tea.QuitMsg); isQuit {
			t.Fatalf("fail=%v: the quit must wait for the sync", fail)
		}
		_, after := m.Update(paid())
		quit := false
		if after != nil {
			_, quit = after().(tea.QuitMsg)
		}
		if quit == fail {
			t.Errorf("fail=%v: quit=%v — a landed sync quits, a failed one cancels the quit (status %q)", fail, quit, m.status)
		}
	}
}

// A refused write drops an owed sync and says so; an owed re-read is fired
// even on the branch that otherwise re-reads nothing.
func TestARefusedWriteAccountsForTheOwedKey(t *testing.T) {
	for _, key := range []string{"R", "r"} {
		m, p := storeFirstModel(t)
		p.epicErr, p.epicFailAt = errors.New("epic-active-clash"), 1
		write := storeFirst(m, "epic move e-two active", func() error { _, err := p.EpicMove("e-two", "active", ""); return err })
		m.onNormalKey(keyMsg(key))
		_, next := m.Update(write())
		if m.owed != owedNone || !m.statusErr {
			t.Fatalf("%s: owed=%d status=%q", key, m.owed, m.status)
		}
		switch key {
		case "R":
			if !strings.Contains(m.status, "the sync did not run — R again") {
				t.Errorf("R: the dropped sync must be named: %q", m.status)
			}
		case "r":
			reloaded := false
			var run func(c tea.Cmd)
			run = func(c tea.Cmd) {
				if c == nil {
					return
				}
				switch msg := c().(type) {
				case tea.BatchMsg:
					for _, s := range msg {
						run(s)
					}
				case reloadDoneMsg:
					reloaded = true
				}
			}
			run(next)
			if !reloaded {
				t.Error("r: the promised re-read must still be fired")
			}
		}
	}
}

// A bare "synced" landing behind a queued write is appended to the row.
func TestASyncLandingBehindAQueuedWriteIsStillSaid(t *testing.T) {
	m, p := scriptedModel(t)
	p.syncReport = board.SyncReport{Complete: true} // nothing to report: no note
	sync := m.onNormalKey(keyMsg("R"))
	if _, c, err := m.commitMove("a", "ready", "ready", 3); err != nil || c == nil {
		t.Fatal(err)
	}
	m.Update(sync())
	if !strings.HasSuffix(m.status, " · synced") {
		t.Errorf("status = %q", m.status)
	}
}

// A second R while a sync runs starts nothing: two `furrow sync` processes
// side by side reported git-failed over a sync that had succeeded.
func TestASecondSyncKeyWaitsForTheFirst(t *testing.T) {
	m, _ := scriptedModel(t)
	first := m.onNormalKey(keyMsg("R"))
	if first == nil || !m.syncing {
		t.Fatal("R must start the sync")
	}
	if c := m.onNormalKey(keyMsg("R")); c != nil || m.status != "a sync is already running" {
		t.Errorf("a second R must start nothing: cmd=%v status=%q", c != nil, m.status)
	}
	m.Update(first())
	if m.syncing || !strings.HasPrefix(m.status, "synced · ") {
		t.Errorf("the landing clears the guard: syncing=%v status=%q", m.syncing, m.status)
	}
	if c := m.onNormalKey(keyMsg("R")); c == nil {
		t.Error("R must sync again once the first has landed")
	}
}

// A failed sync clears the guard too, says it FAILED — "synced: <error>"
// opened every failure with the word for success — and still re-reads: a
// lost push race leaves the co-writer's pulled commits in the working tree,
// and the board kept the old record until an `r` (t-yzta).
func TestAFailedSyncSaysSoAndStillReReads(t *testing.T) {
	m, p := scriptedModel(t)
	p.syncErr = errors.New("a co-writer kept winning the push race")
	const id = "a"
	truth := p.truth
	p.truth = func() *board.Board {
		b := truth()
		b.Task(id).Title = "pulled in by the failed sync"
		return b
	}
	c := m.onNormalKey(keyMsg("R"))
	m.Update(c())
	if m.syncing || !m.statusErr || m.status != "sync failed: a co-writer kept winning the push race" {
		t.Errorf("syncing=%v status=%q", m.syncing, m.status)
	}
	if got := m.b.Task(id).Title; got != "pulled in by the failed sync" {
		t.Errorf("the board must be re-read behind a failed sync, title = %q", got)
	}

	// Landing behind a queued write, the failure is still an error with
	// its text — not a bare label noted as if it were a verdict.
	p.reloadErr = nil
	c = m.onNormalKey(keyMsg("R"))
	if _, w, err := m.commitMove("a", "ready", "ready", 3); err != nil || w == nil {
		t.Fatal(err)
	}
	m.Update(c())
	if !m.statusErr || !strings.Contains(m.status, "sync failed: a co-writer kept winning the push race") {
		t.Errorf("behind a queued write: status=%q err=%v", m.status, m.statusErr)
	}
	m.pending, m.inflight = nil, false

	// The re-read failing too leaves the sync's own error on the row.
	p.reloadErr = errors.New("reading the board")
	c = m.onNormalKey(keyMsg("R"))
	m.Update(c())
	if m.syncing || m.status != "sync failed: a co-writer kept winning the push race" {
		t.Errorf("syncing=%v status=%q", m.syncing, m.status)
	}
}

// The rollback re-read is the only rollback there is: its own failure must
// say the board is showing an unsaved edit, not a generic "reload failed".
func TestRollbackReloadFailureIsHonest(t *testing.T) {
	m, _ := scriptedModel(t)
	m.onReloadDone(reloadDoneMsg{rollback: true, err: errors.New("furrow ls timed out")})
	if !m.statusErr || !strings.Contains(m.status, "unsaved") {
		t.Errorf("status = %q — a failed rollback must warn about the unsaved edit", m.status)
	}
}

// The measurer caches card heights per theme; the background-color answer
// used to swap the theme without rebinding it, splitting render geometry
// from hit-test geometry for the whole session.
func TestThemeSwapRebindsTheMeasurer(t *testing.T) {
	m, _ := scriptedModel(t)
	m.Update(tea.BackgroundColorMsg{Color: color.White}) // light terminal
	if m.ms.th != m.th {
		t.Error("the measurer must be rebound to the theme the renderer uses")
	}
}

// --- follow-up round: findings from the independent review OF the fixes ---

// A queued quick add has no optimistic effect, so when an earlier write's
// failure flushes the queue, the status message is the ONLY trace the typed
// title ever existed.
func TestFlushedQueueTailIsNamedInTheFailure(t *testing.T) {
	m, p := scriptedModel(t)
	p.moveErr = errors.New("no")

	_, cmd, err := m.commitMove("a", "ready", "ready", 3)
	if err != nil || cmd == nil {
		t.Fatal(err)
	}
	press(m, "a")
	m.add.input.SetValue("消えては困る一枚")
	if _, c := m.Update(keyMsg("enter")); c != nil {
		t.Fatal("the add must queue behind the in-flight move")
	}

	rb := m.onPersistDone(cmd().(persistDoneMsg))
	if !strings.Contains(m.status, "dropped 1 queued") || !strings.Contains(m.status, "消えては困る一枚") {
		t.Errorf("status = %q — the flushed add must be named, it has no other trace", m.status)
	}
	if rb == nil {
		t.Error("the failed move still needs its rollback re-read")
	}
}

// An add that itself fails (with nothing optimistic flushed) must not fire a
// rollback re-read — there is nothing to roll back, and the re-read's own
// failure message would claim an unsaved edit that does not exist.
func TestFailedAddAloneSkipsTheRollbackReread(t *testing.T) {
	m, p := scriptedModel(t)
	p.addErr = errors.New("refused")
	press(m, "a")
	m.add.input.SetValue("だめな一枚")
	_, cmd := m.Update(keyMsg("enter"))
	if cmd == nil {
		t.Fatal("an idle queue must fire the add")
	}
	m.onPersistDone(cmd().(persistDoneMsg))
	if m.rollingBack {
		t.Error("a failed add with an empty tail must not arm the rollback window — nothing was optimistically applied")
	}
	if m.mode != modeAdd || m.add == nil || m.add.input.Value() != "だめな一枚" {
		t.Error("the refusal must hand the typed title back by reopening the modal")
	}
	if !m.statusErr || strings.Contains(m.status, "rolling back") {
		t.Errorf("status = %q — fail loudly, but do not claim a rollback", m.status)
	}
}

// The edit overlay deliberately opens the peek; the wheel must keep
// scrolling it there (the modality guard used to sit above the inPeek
// branch, making a long body unreadable while editing).
func TestPeekWheelScrollsUnderTheEditOverlay(t *testing.T) {
	m, _ := scriptedModel(t)
	m.selectID("a", false)
	m.enterEdit()
	m.vp.SetContent(strings.Repeat("行\n", 200))
	px, py, _, _ := m.peekBox()
	m.Update(tea.MouseWheelMsg{X: px + 2, Y: py + 2, Button: tea.MouseWheelDown})
	if m.vp.YOffset() == 0 {
		t.Error("the wheel must scroll the peek while the edit overlay is up")
	}
}

// A lifted card is not a modal overlay: the wheel keeps scrolling columns in
// move mode so the destination can be found.
func TestBoardWheelStillWorksInMoveMode(t *testing.T) {
	m := advTallModel(t, 140, 12) // short enough that backlog overflows
	const lane = "backlog"
	m.enterMove()
	c := m.lay.Col(lane)
	before := c.Scroll
	m.Update(tea.MouseWheelMsg{X: c.X + 2, Y: boardTop + 2, Button: tea.MouseWheelDown})
	if m.scroll[lane] != before+1 {
		t.Errorf("scroll = %d, want %d — move mode must not freeze the wheel", m.scroll[lane], before+1)
	}
}

// ctrl+c must work even on the keystroke where a reconcile has just dropped
// the edited task (editTask closes the overlay and used to swallow it).
func TestCtrlCQuitsWhenTheEditedTaskVanished(t *testing.T) {
	m, _ := scriptedModel(t)
	m.selectID("a", false)
	m.enterEdit()
	m.b.Task("a").ID = "zz" // simulate the reconcile losing the id
	c := m.onKey(ctrlC())
	if c == nil {
		t.Fatal("ctrl+c after the task vanished produced no Cmd")
	}
	if _, ok := c().(tea.QuitMsg); !ok {
		t.Fatalf("got %T, want quit", c())
	}
}

// cycleLane used to bypass commitMove: during a rollback it mutated the board
// FIRST and only then hit enqueuePersist's refusal — breaking "refuse the
// GESTURE, not just its enqueue" for exactly one gesture (t-8nyd).
func TestCycleLaneIsRefusedWhileRollingBack(t *testing.T) {
	m, p := scriptedModel(t)
	if !m.selectID("a", false) {
		t.Fatal("could not select a")
	}
	m.rollingBack = true

	if cmd := m.cycleLane(+1); cmd != nil {
		t.Fatal("a refused lane cycle must not fire a persist")
	}
	if got := m.b.Task("a").Status; got != "ready" {
		t.Errorf("the board mutated under the refusal: a is in %q, want ready", got)
	}
	if !m.statusErr {
		t.Error("the refusal must surface as a status error")
	}
	if len(p.calls) != 0 {
		t.Errorf("the store saw %v during a rollback", p.calls)
	}
}

// The landing slot with a filter active: after the last card the destination
// SHOWS, not past the ones the filter hides — the slot every other gesture's
// boardInsertIndex arithmetic names. Without this pin, a revert to the old
// full-lane-end append passes the whole suite (the unfiltered e2e cannot tell
// them apart).
func TestCycleLaneLandsAfterTheLastVisibleCard(t *testing.T) {
	m := cycleLaneBoard(t, "p1")
	if cmd := m.cycleLane(+1); cmd == nil {
		t.Fatal("the cycle did not fire a persist")
	}
	if got := strings.Join(ids(m.b.LaneTasks("in-progress")), ","); got != "p1,a,p2,p3" {
		t.Errorf("in-progress = %s, want p1,a,p2,p3 — after the last VISIBLE card", got)
	}
}

// A destination the filter EMPTIED: nothing visible to land after, so the card
// takes the lane's top — the same slot a mouse drop into that emptied column
// takes (boardInsertIndex's len(vis)==0 arm), so the two gestures agree about
// one visible state.
func TestCycleLaneIntoAFilterEmptiedLaneLandsOnTop(t *testing.T) {
	m := cycleLaneBoard(t)
	if cmd := m.cycleLane(+1); cmd == nil {
		t.Fatal("the cycle did not fire a persist")
	}
	if got := strings.Join(ids(m.b.LaneTasks("in-progress")), ","); got != "a,p1,p2,p3" {
		t.Errorf("in-progress = %s, want a,p1,p2,p3 — the emptied column's top", got)
	}
}

// cycleLaneBoard is a board whose in-progress lane is p1,p2,p3 with only the
// uiIDs (plus the grabbed card a in ready) surviving a label:ui filter, cursor
// on a.
func cycleLaneBoard(t *testing.T, uiIDs ...string) *Model {
	t.Helper()
	ui := map[string]bool{"a": true}
	for _, id := range uiIDs {
		ui[id] = true
	}
	mk := func(id, lane string, prio int) *board.Task {
		x := &board.Task{ID: id, Title: "card " + id, Status: lane, Priority: prio}
		if ui[id] {
			x.Labels = []string{"ui"}
		}
		return x
	}
	m := New(memstore.NewWith(board.NewBoard([]*board.Task{
		mk("a", "ready", 10),
		mk("p1", "in-progress", 10), mk("p2", "in-progress", 20), mk("p3", "in-progress", 30),
	})), Options{})
	m.w, m.h = 240, 50
	m.applyFilter("label:ui")
	m.recompute()
	m.relayout()
	if !m.selectID("a", false) {
		t.Fatal("could not select a")
	}
	return m
}
