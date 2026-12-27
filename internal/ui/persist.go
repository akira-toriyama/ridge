package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/akira-toriyama/ridge/internal/board"
)

// The optimistic-write machinery.
//
// Every mutation is applied to the in-memory board FIRST, on the UI thread —
// the render after Update already shows it — and the store write runs behind
// it inside a tea.Cmd. Measured against the real 906-task store that write is
// 85-115ms, and 280ms when a lane respaces: blocking the event loop for it
// would make every drop a visible hitch, which is why this queue exists.
//
// Exactly one write is in flight at a time. Ordering is not a nicety: two
// reorders in the same lane anchor on neighbour ids ("--before t-x"), and
// landing them out of order would invert the second gesture's intent.
type persistOp struct {
	label string
	run   func() (renumbered []string, err error)
	// noLocal marks a STORE-FIRST write: nothing was applied to the board, so
	// the store's answer is the only place the change exists. Two consequences,
	// both handled in onPersistDone: a refusal needs no rollback (there is no
	// optimistic half to undo), and a SUCCESS needs a re-read, because the
	// board cannot show what it was never told. The quick add and the whole
	// epic family are the members.
	noLocal bool
	// addedID is non-nil only for a quick add: the store invents the id, so
	// run writes it here and onPersistDone lands the cursor on it. Everything
	// else about an add rides the same strictly-serial queue as the other
	// writes — a second furrow process mutating the same git-backed store is
	// exactly what the queue exists to prevent.
	addedID *string
	// The submission the add carried, kept so a store refusal can hand the
	// typed text back (reopen the modal) instead of eating it (t-74y3).
	// addRaw is the line as TYPED, inline tokens and all — the reopened modal
	// restores it, so a due form furrow refused comes back editable. The parsed
	// title is NOT kept: label already carries it as "add <title>", and that is
	// what a failure note quotes.
	// addOpts is the INHERITED context only, pre-apply: the reopened modal
	// re-parses addRaw live, and Draft is the one field apply() ORs instead
	// of assigning, so storing the composed opts would make a typed is:draft
	// unclearable after a refusal — delete the token, the chip stays.
	addRaw  string
	addOpts board.AddOptions
	// The same contract for the new-box modal: an epic add is store-first, so
	// a refused one leaves no trace on the board at all — the reopened modal
	// is the only thing that keeps the typed title alive.
	epicAddTitle string
	// note carries prose the WRITE computed — an epic move's
	// previous-box suggestion, which furrow derives from its own activation
	// stamps and ridge cannot, and a close's series report (repeatLine), whose
	// successor id exists nowhere else until the re-read. run fills it on the
	// queue's goroutine and the UI thread reads it only after persistDoneMsg
	// has crossed the channel back, the same handoff addedID uses.
	note *string
	// gesture is the status line the gesture itself wrote when it applied
	// ("closed t-x — unblocked 2 task(s)", "respaced done (2 neighbours
	// renumbered)"), kept so the landing note EXTENDS it instead of replacing
	// it: those facts are said nowhere else, and the write lands ~100ms
	// later. "" when the gesture wrote none — the label leads the note then.
	// Optimistic ops only; a store-first op's line is the "waiting" placeholder.
	gesture string
	// reloadOnFail marks a store-first write whose REFUSAL may still have
	// moved the store (a batch the adapter judged short). The failure path
	// re-reads for it even when nothing else is unread — a plain reload, not
	// the rollback: there is no optimistic half, so "unsaved edit" would lie.
	reloadOnFail bool
}

type persistDoneMsg struct {
	label string
	ms    int
	err   error
}

// reloadDoneMsg reports an async store re-read: an explicit reload, the
// post-queue reconcile, a sync, or a rollback. label is the note to show;
// "" is the silent reconcile. rollback marks the re-read that IS the
// rollback of a failed write — its failure must say "your edit is unsaved",
// not the generic "reload failed".
type reloadDoneMsg struct {
	label    string
	ms       int
	rollback bool
	err      error
	// note is prose the trigger computed — a sync's publish report
	// (syncNote) — appended to the label's line when the reload applies.
	note string
	// sync marks the landing of syncCmd, whatever its outcome.
	sync bool
	// lead is the line a drain-paid read lands BEHIND: the write's own
	// landing note, said nowhere else (payOwed).
	lead string
	// syncErr is a sync that failed while the re-read behind it applied.
	syncErr error
}

// inFlightNote opens both promise lines; payOwed tells them from a landing
// note by it.
const inFlightNote = "writes in flight — "

// owedStoreKey is `r` or `R` pressed while writes were in flight. Neither
// may run beside the queue's furrow process, so the note promised it for
// "once they land". The sync was never run, and both lines stayed on the
// row after the queue had drained (t-nqek; the drain did re-read, in
// silence). The drain pays the key instead, in place of that silent
// re-read; R outranks r, a sync being a re-read too.
type owedStoreKey int

const (
	owedNone owedStoreKey = iota
	owedReload
	owedSync
)

// markUnread records that a write LANDED in a live store and the board has not
// re-read it (Model.unreadLanded; storeFirst narrows it to Model.storeFirstUnread).
// Production code writes the two flags only here and in clearUnread, so
// storeFirstUnread ⇒ unreadLanded holds by construction rather than by every
// landing site remembering to set both.
func (m *Model) markUnread(storeFirst bool) {
	m.unreadLanded = true
	if storeFirst {
		m.storeFirstUnread = true
	}
}

// clearUnread closes the unread window. Only a re-read that APPLIED may call
// it — see the note on Model.unreadLanded for why firing one is not enough.
func (m *Model) clearUnread() {
	m.unreadLanded, m.storeFirstUnread = false, false
}

// refuseWhileRollingBack refuses a gesture before it commits anything the
// window cannot take back. The three enqueue entrances refuse through it too,
// but by then a caller may already have mutated m.b or closed a modal over
// hand-typed text, and those outlive the message: the mutation stays on screen
// until the rollback re-read lands, and permanently if that re-read fails,
// since onReloadDone clears the window without restoring the board.
//
// The status line is not what breaks — the Done handler's note() is overwritten
// by the queue's fail() inside the same Update, and applyCheck never notes at
// all, so no success is ever rendered (measured). The board is.
//
// Calling it one layer earlier keeps the same wording and the same
// apply/refused debug event: the trail a "my edit vanished" report is read
// from must not lose the refusal because it moved.
func (m *Model) refuseWhileRollingBack(label string) bool {
	if !m.rollingBack {
		return false
	}
	// TestDebugLogRecordsFailureAndRollbackRefusal reads this sequence.
	m.dbg.event("apply", "refused", map[string]any{"label": label, "why": "rolling-back"})
	m.fail("%s dropped — the store refused the last write, rolling back", label)
	return true
}

// queueBusy reports whether a write is running or waiting — the state every
// reload, sync and reconcile guard checks before racing the queue's own furrow
// process.
func (m *Model) queueBusy() bool { return m.inflight || len(m.pending) > 0 }

// queueOp appends one op and starts the queue when it is idle. Nil when a
// write is in flight — the queue drains itself from onPersistDone.
func (m *Model) queueOp(op persistOp) tea.Cmd {
	fields := map[string]any{"label": op.label}
	if op.noLocal {
		fields["storeFirst"] = true
	}
	m.dbg.event("apply", "enqueue", fields)
	m.pending = append(m.pending, op)
	if m.inflight {
		return nil
	}
	return m.firePersist()
}

// enqueuePersist queues one store write whose effect is already on the board.
func (m *Model) enqueuePersist(label string, run func() ([]string, error)) tea.Cmd {
	return m.enqueuePersistNoting(label, "", nil, run)
}

// enqueuePersistNoting is enqueuePersist with a place for prose the write
// itself computes (persistOp.note) — the two closes' series report — and the
// gesture's own line for it to extend (persistOp.gesture).
func (m *Model) enqueuePersistNoting(label, gesture string, note *string, run func() ([]string, error)) tea.Cmd {
	// This write's indices and anchors were computed against the state the
	// store refused; the rollback re-read about to land reverts its local half.
	if m.refuseWhileRollingBack(label) {
		return nil
	}
	return m.queueOp(persistOp{label: label, gesture: gesture, note: note, run: run})
}

func (m *Model) firePersist() tea.Cmd {
	m.inflight = true
	op := m.pending[0]
	return func() tea.Msg {
		start := time.Now()
		// The store's respace report is discarded here on purpose: the board
		// has already been respaced locally by MoveTo, whose own report is
		// what the status line quotes. The port still returns it — it is the
		// documented shape of a furrow write — but this queue has no use for
		// it, and carrying it in the message only looked like it did.
		_, err := op.run()
		return persistDoneMsg{label: op.label,
			ms: int(time.Since(start).Milliseconds()), err: err}
	}
}

// onPersistDone pops the queue: the next write, or — once drained — one
// silent reconcile so the board converges on the store's own truth (respaced
// priorities, close stamps, epic progress): a re-read on a live provider, a
// requery on the fixture (whose board mutates in place, so only the filter
// verdict can be stale).
func (m *Model) onPersistDone(msg persistDoneMsg) tea.Cmd {
	op := m.pending[0]
	m.inflight = false
	m.pending = m.pending[1:]
	m.lastPersist = fmt.Sprintf("%s %dms", msg.label, msg.ms)
	if msg.err != nil {
		// The optimistic edit lied. Everything queued behind it computed its
		// anchors from a board state the store never reached, so drop it all
		// and re-read: the reload IS the rollback. A quit waiting on the
		// flush is cancelled — exiting on top of a failed write would make
		// the loss silent.
		flushed := m.pending
		m.pending = nil
		m.quitting = false
		// The refusal's line replaces the promise, so it says what became
		// of it: an owed sync does not run behind a refused write, and an
		// owed re-read is the one each branch below fires (or adds).
		owed := m.owed
		m.owed = owedNone

		// The flushed tail is named, not just counted: a queued quick add
		// has NO optimistic effect, so nothing on the board even hints that
		// the typed title was thrown away — the message is its only trace.
		labels := make([]string, len(flushed))
		for i, f := range flushed {
			labels[i] = f.label
		}
		loss := ""
		if len(labels) > 0 {
			loss = fmt.Sprintf(" · dropped %d queued: %s", len(labels), strings.Join(labels, ", "))
		}
		if owed == owedSync {
			loss += " · the sync did not run — R again"
		}
		m.dbg.event("persist", "fail", map[string]any{
			"label": msg.label, "ms": msg.ms, "err": msg.err.Error(), "dropped": labels,
		})

		// Roll back only what was optimistically applied. Store-first writes
		// apply nothing, so a failure chain of those alone needs no re-read —
		// and claiming "unsaved edit" over one would be a lie.
		needRollback := !op.noLocal
		for _, f := range flushed {
			if !f.noLocal {
				needRollback = true
			}
		}
		// A refused add hands its typed title back by reopening the modal —
		// unless the user has already moved on to another mode (see
		// reopenRefusedAdd). Batched with the rollback so neither is lost.
		var reopen tea.Cmd
		if op.addedID != nil {
			reopen = m.reopenRefusedAdd(op)
		}
		if op.epicAddTitle != "" {
			reopen = m.reopenRefusedEpicAdd(op)
		}
		if !needRollback {
			if m.unreadLanded || op.reloadOnFail {
				// An earlier write LANDED and the board has not re-read it.
				// Nothing was applied optimistically here, so no ROLLBACK
				// re-read is coming — and without a plain one a store-first
				// write stays invisible until the next `r`. Deliberately a
				// plain reload, not rollbackReloadCmd: its failure message
				// claims the board may show an unsaved edit, which would be a
				// lie. The pending cursor jump is deliberately NOT cleared —
				// a re-read is on its way, so the add it belongs to can still
				// be delivered. The flag is cleared by that re-read, not here.
				m.fail("%s: %v%s", msg.label, msg.err, loss)
				return tea.Batch(m.reloadCmd(""), reopen)
			}
			// No re-read is coming, so a cursor jump parked by an earlier
			// successful add would fire at some unrelated future reload.
			m.selectAfterReload = ""
			m.fail("%s: %v%s", msg.label, msg.err, loss)
			if owed == owedReload {
				// Nothing else re-reads on this branch, and `r` was promised.
				return tea.Batch(reopen, m.reloadCmd(""))
			}
			// The sweep's previews may still be waiting on this drain.
			return tea.Batch(reopen, m.sweepAfterWrite())
		}
		// Until the re-read lands the board keeps showing the refused state,
		// so `rollingBack` refuses new writes — otherwise one keystroke in
		// that window both preempts the re-read and can address the wrong
		// store row (t-74y3). The rollback re-read is a full one, so it also
		// delivers whatever had landed — and clears unreadLanded when it applies.
		m.rollingBack = true
		m.fail("%s: %v%s — rolling back", msg.label, msg.err, loss)
		return tea.Batch(m.rollbackReloadCmd(), reopen)
	}
	m.dbg.event("persist", "done", map[string]any{"label": msg.label, "ms": msg.ms})
	if m.prov.Live() {
		// The store moved and the board has not re-read it (see
		// Model.unreadLanded). Never set on the fixture: there the board IS the
		// store, the store-first branch below re-reads synchronously, and
		// prov.Reload() is the DISCARD operation — firing it later would throw
		// the session's own epic edits away.
		m.markUnread(op.noLocal)
	} else if op.noLocal {
		// The write landed and the board was never told. A live store converges
		// on the reconcile at the end of the drain (or on the refusal path's
		// re-read); the fixture has no reconcile there — it requeries instead —
		// so it re-reads right here, the shape the quick add has always used.
		m.reload()
		// The fixture's sweep previews are synchronous too; the Cmd is nil.
		m.sweepAfterWrite()
	}
	if op.noLocal {
		// The gesture's own note said "waiting for furrow"; replace it now that
		// the wait is over, and carry whatever prose the write computed.
		if op.note != nil && *op.note != "" {
			m.note("%s · %s", op.label, *op.note)
		} else if op.addedID == nil {
			m.note("%s", op.label)
		}
	} else if op.note != nil && *op.note != "" {
		// An optimistic write that computed prose: a close that advanced a
		// series. The gesture's own line stays as the lead — "unblocked 2
		// task(s)" or "respaced …" is said nowhere else, and the write landed
		// ~100ms after it was written — and the reconcile below (silent) is
		// what puts the successor's card on the board.
		lead := op.gesture
		if lead == "" {
			lead = op.label
		}
		m.note("%s · %s", lead, *op.note)
	}
	if op.addedID != nil && *op.addedID != "" {
		id := *op.addedID
		if m.prov.Live() {
			// The reconcile below (or the drain's, when more writes are
			// queued) delivers the card; land the cursor on it then.
			m.selectAfterReload = id
		} else {
			m.selectID(id, true)
		}
		m.note("added %s", id)
	}
	if len(m.pending) > 0 {
		return m.firePersist()
	}
	if m.quitting && m.owed != owedSync {
		return tea.Quit
	}
	if m.prov.Live() {
		if c := m.payOwed(); c != nil {
			return c
		}
		return m.reloadCmd("")
	}
	// The fixture drain reloads nothing, so the sweep's deferred read is owed
	// here (a live drain's reload reaches it through onReloadDone).
	return tea.Batch(m.requery(), m.sweepAfterWrite())
}

// quitOrFlush is every quit key's guard: leaving with writes still queued
// would race the store (the child process would finish, but nothing would be
// left to report a failure), so quit waits for the drain instead — saying so,
// because with the store's 15s timeout in the worst case a silent wait reads
// as a hang. Only a FAILED write cancels the quit — and the held body's
// refused replay (applyEditorBody), which removes from the drain the very
// write the quit was armed on.
func (m *Model) quitOrFlush() tea.Cmd {
	if m.queueBusy() || m.heldBody != nil {
		if !m.quitting {
			m.quitting = true
			// APPENDED to the gesture's own report, not replacing it — the
			// user needs both "what my last edit did" and "why q did not
			// quit yet".
			m.status += " — quitting once the queued writes land"
		}
		return nil
	}
	return tea.Quit
}

// enqueueAdd queues a quick add. It rides the same queue as every other
// write (never a bare Cmd racing the queue's own furrow process), but unlike
// them it applies nothing optimistically — the store invents the id, so the
// card appears at the reconcile that follows the drain.
func (m *Model) enqueueAdd(title, raw string, inherited, opts board.AddOptions) tea.Cmd {
	// Backstop only — onAddKey refuses first and keeps the modal (and the
	// typed title) open. A future caller must not be able to slip a write
	// into the window just because it skipped the modal.
	if m.refuseWhileRollingBack("add " + title) {
		return nil
	}
	prov := m.prov
	id := new(string)
	return m.queueOp(persistOp{
		label:   "add " + title,
		noLocal: true,
		addedID: id,
		addRaw:  raw,
		addOpts: inherited,
		run: func() ([]string, error) {
			got, err := prov.Add(title, opts)
			*id = got
			return nil, err
		},
	})
}

// enqueueStoreFirstOp queues a write whose effect exists ONLY in the store —
// the epic family (board.Provider's epic methods) and nothing else. It shares
// the queue with the optimistic writes so ordering and the quit-flush still
// hold; what differs is that a refusal rolls nothing back and a success has
// to be re-read before the board can show it (see persistOp.noLocal). The op
// arrives pre-shaped so a write can carry its own payload — the epic add's
// typed title (epicAddTitle) rides here.
func (m *Model) enqueueStoreFirstOp(op persistOp) tea.Cmd {
	// Stamped, never trusted from the caller: an op through this entrance is
	// store-first by definition, and one that forgot the flag would be rolled
	// back as if it had an optimistic half.
	op.noLocal = true
	// This write's SUBJECT (an epic id) survives a rollback, but letting it
	// through would preempt the re-read that is the rollback — the t-74y3
	// window.
	if m.refuseWhileRollingBack(op.label) {
		return nil
	}
	return m.queueOp(op)
}

// storeFirstWrite is the funnel every store-first surface (the epic overlay,
// the sweep) queues through: the repeat refusal, the rollback-window refusal,
// then the "waiting for furrow" note. what names the surface's write in the
// refusal ("a box write", "a sweep write").
func (m *Model) storeFirstWrite(op persistOp, what string) tea.Cmd {
	if m.refuseWhileWriting(op.label, what) {
		return nil
	}
	queued := len(m.pending)
	cmd := m.enqueueStoreFirstOp(op)
	if len(m.pending) == queued {
		// Refused inside the rollback window, which already said why. A nil cmd
		// alone does NOT mean refused — an epic write queued behind an
		// in-flight task write also returns nil — so the queue length is what
		// distinguishes them, and noting unconditionally would erase the
		// refusal the user has not read yet.
		return nil
	}
	m.note("%s — waiting for furrow", op.label)
	return cmd
}

// refuseWhileWriting reports (and explains) that a second store-first gesture
// must wait.
//
// A store-first write changes nothing on screen until it lands, so pressing
// again is the natural mistake — and the queue would happily carry both. The
// harm is not that furrow refuses the repeat (moving a box to the lane it is in
// is exit 0, changed:[], and adds no second line to its record). It is that the overlay's rows still show the PRE-write values, so the
// second gesture is aimed at a board the user cannot yet see, and its report
// lands on the status line over the first write's.
func (m *Model) refuseWhileWriting(label, what string) bool {
	switch {
	case m.storeFirstInflight():
		m.fail("%s — %s is still in flight; the board re-reads when it lands", label, what)
	case m.storeFirstUnread:
		// The window AFTER the write landed and BEFORE its re-read arrives. The
		// queue is empty, so the in-flight check above passes — but the rows are
		// still the pre-write ones, so a toggle here recomputes from a stale
		// value and a dep removal addresses an edge furrow has already dropped
		// ("X is not a dependency of Y").
		// Names the way out: `r` answers on the board and on the overlay's
		// menu, not in the stage this refusal lands in, and after a failed
		// rollback re-read nothing else will fire one.
		m.fail("%s — the last store-first write landed; waiting for the board to re-read it (esc out, then r)", label)
	default:
		return false
	}
	return true
}

// storeFirstInflight reports whether a store-first write is queued or running.
// A store-first gesture shows nothing until the write lands (~85-115ms plus the
// re-read), so the surface that issues one refuses a repeat rather than let an
// impatient second keypress aim at values the board has not updated yet
// (refuseWhileWriting above has the reasoning).
// The in-flight op is still m.pending[0] — firePersist reads it without
// popping and onPersistDone pops afterwards — so one loop covers both.
func (m *Model) storeFirstInflight() bool {
	for _, op := range m.pending {
		if op.noLocal {
			return true
		}
	}
	return false
}

// persistPlacement queues the store write for id's already-applied placement,
// anchored on its neighbours in the FULL destination lane as it stands after
// the local apply — the anchors are computed on the UI thread precisely so the
// background write never has to read a board that is still being edited.
//
// gesture is the respace note commitMove wrote, or "" (persistOp.gesture).
func (m *Model) persistPlacement(id, lane, gesture string) tea.Cmd {
	before, after := m.b.Neighbors(id)
	// A placement into the done lane is a close, and `furrow set --lane done`
	// advances a series exactly as `done` does — so the drag and the keyboard
	// move announce the successor the way `d` does.
	note := new(string)
	return m.enqueuePersistNoting("move "+id, gesture, note, func() ([]string, error) {
		rep, err := m.prov.PersistMove(id, lane, before, after)
		if rep.Repeat != nil {
			*note = repeatLine(rep.Repeat)
		}
		return rep.Renumbered, err
	})
}

// repeatLine is the one line a close's series report renders: `furrow
// done`'s own words (seriesLine in furrow's cli), each date and the settled day
// as the board-calendar day every ridge surface spells dates in. The successor's card arrives with the
// re-read; this line is what names it, and until the re-read the only place
// the id exists on screen.
func repeatLine(r *board.RepeatReport) string {
	line := "repeat: series complete — no further occurrences"
	if r.Created != "" {
		line = "repeat: next " + seriesDates(r.Start, r.Due) + " (" + r.Created + ")"
	}
	if r.Skipped > 0 {
		line += fmt.Sprintf(" — %d occurrence(s) skipped", r.Skipped)
	}
	if !r.Settled.IsZero() {
		line += " — settled through " + r.Settled.In(board.Zone()).Format("2006-01-02")
	}
	return line
}

// seriesDates spells the dates an occurrence carries: a series counts from a
// due or from a start, and one with both hands both on.
func seriesDates(start, due time.Time) string {
	var dates []string
	if !start.IsZero() {
		dates = append(dates, "start "+start.In(board.Zone()).Format("2006-01-02"))
	}
	if !due.IsZero() {
		dates = append(dates, "due "+due.In(board.Zone()).Format("2006-01-02"))
	}
	return strings.Join(dates, ", ")
}

// reloadKey is `r`, from the board and from every full-screen view
// (fullScreenKey): the store keys are the board's, not a view's, and a
// body edited from the overview once had no way to re-read or publish
// until the board was back (t-mznb).
func (m *Model) reloadKey() tea.Cmd {
	if m.queueBusy() {
		// The reload would race the queue's own furrow process, land
		// behind the guard in onReloadDone and be dropped — leaving
		// "reloading…" on screen forever. The drain reconciles anyway.
		// A live drain pays it; the fixture's drain re-reads nothing (its
		// Reload is the discard), so nothing is owed there.
		if m.prov.Live() && m.owed == owedNone {
			m.owed = owedReload
		}
		m.note(inFlightNote + "the board re-reads itself once they land")
		return nil
	}
	label := "reloaded"
	if !m.prov.Live() {
		label = "reloaded from the fixture — session edits discarded"
	}
	m.note("reloading…")
	return m.reloadCmd(label)
}

// syncKey is `R` (reloadKey says where from).
func (m *Model) syncKey() tea.Cmd {
	if !m.prov.Live() {
		m.note("the fixture has no store to sync")
		return nil
	}
	if m.syncing {
		// A second `furrow sync` beside the first found the first one's
		// commit already made and reported git-failed over a sync that
		// had succeeded (measured with the two presses 30ms apart).
		m.note("a sync is already running")
		return nil
	}
	if m.queueBusy() {
		m.owed = owedSync
		m.note(inFlightNote + "the sync runs once they land")
		return nil
	}
	m.syncing = true
	m.note("syncing…")
	return m.syncCmd()
}

// payOwed is the drain paying the store key pressed while it was busy; nil
// when none is owed. The read lands behind the line the drain leaves — the
// last write's landing note ("closed t-x · repeat: next due …", a box
// close's disclosure), which a labelled landing would otherwise replace —
// unless that line is still the promise, which becomes the read's own
// progress word. A quit waiting on the drain waits for an owed sync too
// (onReloadDone quits behind it): `R` then `q` once exited with the sync
// promised on the last frame and never run.
func (m *Model) payOwed() tea.Cmd {
	owed := m.owed
	m.owed = owedNone
	var read tea.Cmd
	word := ""
	switch owed {
	case owedSync:
		m.syncing = true
		read, word = m.syncCmd(), "syncing…"
	case owedReload:
		read, word = m.reloadCmd("reloaded"), "reloading…"
	default:
		return nil
	}
	lead := m.status
	if strings.HasPrefix(lead, inFlightNote) || lead == "" {
		lead = ""
		m.note("%s", word)
	}
	return func() tea.Msg {
		msg, _ := read().(reloadDoneMsg)
		msg.lead = lead
		return msg
	}
}

func (m *Model) reloadCmd(label string) tea.Cmd {
	return m.reloadCmdOpts(label, false)
}

// rollbackReloadCmd is the re-read that undoes a failed optimistic write.
func (m *Model) rollbackReloadCmd() tea.Cmd {
	return m.reloadCmdOpts("", true)
}

func (m *Model) reloadCmdOpts(label string, rollback bool) tea.Cmd {
	prov := m.prov
	return func() tea.Msg {
		start := time.Now()
		err := prov.Reload()
		return reloadDoneMsg{label: label, rollback: rollback,
			ms: int(time.Since(start).Milliseconds()), err: err}
	}
}

// syncCmd runs the store's git sync and re-reads, as one background step —
// the pull may have brought other machines' writes in, and that holds for a
// sync that then FAILED: a lost push race leaves the co-writer's commits in
// the working tree, and the board kept the old record under furrow's "the
// board is unchanged" until an `r` (t-yzta). The failure's label is its own:
// "synced: <error>" opened every failed sync with the word for success.
func (m *Model) syncCmd() tea.Cmd {
	prov := m.prov
	return func() tea.Msg {
		start := time.Now()
		note := ""
		rep, err := prov.Sync()
		if err == nil {
			// Only a sync that answered has a report; the zero value would
			// read as "incomplete".
			note = syncNote(rep)
			return reloadDoneMsg{label: "synced", note: note, sync: true,
				ms: int(time.Since(start).Milliseconds()), err: prov.Reload()}
		}
		msg := reloadDoneMsg{label: "sync failed", sync: true, syncErr: err}
		if prov.Reload() != nil {
			// Both failed: the sync's error is the one to read.
			msg.syncErr, msg.err = nil, err
		}
		msg.ms = int(time.Since(start).Milliseconds())
		return msg
	}
}

// syncNote is what the status line owes the user after a sync: the bodies it
// published, the modified ones it left on this checkout (board.SyncReport
// says what those are; the wording blames nobody, because a previous
// session's own write and another operator's WIP look the same), and a
// stash left behind. A board with nowhere to push is only committed, and the
// words say so. Three ids per list keeps the widest shape — seven and seven, a
// stash — inside the 240-column floor (pinned by test); "" when there is
// nothing to say.
func syncNote(r board.SyncReport) string {
	const shown = 3
	var parts []string
	landed, lands := "published", "publishes"
	if r.LocalOnly {
		landed, lands = "committed", "commits"
		parts = append(parts, "local only")
	}
	if n := len(r.Committed); n > 0 {
		parts = append(parts, fmt.Sprintf("%s %d: %s", landed, n, firstIDs(r.Committed, shown)))
	}
	if n := len(r.Pending); n > 0 {
		parts = append(parts, fmt.Sprintf("NOT %s %d: %s (modified here — furrow sync --include-body <id> %s yours)",
			landed, n, firstIDs(r.Pending, shown), lands))
	}
	if r.Stash > 0 {
		parts = append(parts, fmt.Sprintf("stash left behind: %d (furrow sync --json)", r.Stash))
	}
	if !r.Complete && len(r.Pending) == 0 && r.Stash == 0 {
		// A forward guard: furrow's one other leftover is a pull-only sync's
		// (sync.go's Unpublished), which ridge never runs, so this fires only
		// if furrow grows another.
		parts = append(parts, "incomplete — furrow sync --json says what is left")
	}
	return strings.Join(parts, " · ")
}

func (m *Model) onReloadDone(msg reloadDoneMsg) tea.Cmd {
	if msg.sync {
		m.syncing = false
		if m.quitting {
			// The quit waited on an owed sync (payOwed). Only a failed one
			// cancels it, as a failed write does: leaving on top of it
			// would make the failure silent.
			if msg.err == nil && msg.syncErr == nil {
				return tea.Quit
			}
			m.quitting = false
		}
	}
	label := msg.label
	if label == "" {
		label = "reload"
	}
	if msg.lead != "" {
		label = msg.lead + " · " + label
	}
	if msg.err != nil {
		m.dbg.event("persist", "reloadfail", map[string]any{
			"label": label, "ms": msg.ms, "rollback": msg.rollback, "err": msg.err.Error(),
		})
		if msg.rollback {
			// The one reload that must not fail quietly: until a re-read
			// lands, the board keeps showing the write the store refused.
			// CLEAR the window even so — gating every write forever behind
			// a re-read that may never succeed trades a lying board for a
			// dead one; the message hands the user the retry.
			//
			// The unread window is NOT cleared: a write that LANDED is still
			// unread, so store-first gestures stay refused (they gate nothing
			// else) until a re-read applies — `r` from the board (or the
			// overlay's menu), which the refusal names.
			m.rollingBack = false
			// The held $EDITOR body still applies: its payload is complete
			// (id + full text, no indices), and dropping it here would lose
			// hand-typed work to a reload that merely failed. Released
			// BEFORE the failure message so press-r is what the user is
			// left reading, not the replay's own note.
			heldBody := m.releaseHeldBody()
			m.sweepReadStalled()
			m.fail("rollback re-read failed — the board may show an unsaved edit; press r to retry (%v)", msg.err)
			return heldBody
		}
		m.sweepReadStalled()
		m.closeGateReadFailed()
		switch {
		case msg.note != "":
			// The re-read failed, not the sync: its verdict still stands, is
			// said nowhere else, and leads — the line is truncated at the
			// right, and a long git error would take the verdict with it.
			m.fail("%s · %s · re-read failed: %v", label, msg.note, msg.err)
		case m.statusErr && msg.label == "" && !strings.Contains(m.status, " · reload: "):
			// An unlabelled re-read failing under an unread refusal: the
			// refusal leads — a stale $EDITOR save names its kept file only
			// there. Once: a second failure replaces the first.
			m.fail("%s · %s: %v", m.status, label, msg.err)
		default:
			m.fail("%s: %v", label, msg.err)
		}
		return nil
	}
	if m.queueBusy() {
		// A write landed behind this snapshot. Applying it now would yank the
		// user's newer optimistic edits back; the queue's own reconcile will
		// re-read once it drains. (A rollback re-read never skips here: while
		// rollingBack every write path refuses, so the queue stays empty by
		// construction until the window closes.)
		//
		// Recorded because a skipped snapshot is exactly the kind of ghost a
		// "the board didn't update" report hinges on — nothing on screen
		// distinguishes it from a reload that never ran.
		m.dbg.event("persist", "reloadskip", map[string]any{"label": label, "ms": msg.ms})
		if msg.syncErr != nil {
			m.fail("%s: %v", label, msg.syncErr)
			return nil
		}
		if msg.note != "" || msg.sync {
			// The snapshot waits for the drain; the sync's verdict does not —
			// it is the only place the user learns a body stayed home, or
			// that the sync ran at all (a bare "synced" was dropped here).
			// APPENDED to the in-flight gesture's own line, not replacing it:
			// "closed t-x — unblocked N" is said nowhere else either, and the
			// drain's reload carries no label to re-say it (found by review).
			said := label
			if m.status != "" {
				said = m.status + " · " + label
			}
			if msg.note != "" {
				said += " · " + msg.note
			}
			wasErr := m.statusErr
			m.note("%s", said)
			m.statusErr = wasErr
		}
		return nil
	}
	seat := m.takeSeat()
	m.reload()
	orphaned := m.closeOrphanedOverlay()
	moved := m.reseat(seat)
	m.dbg.event("persist", "reload", map[string]any{"label": label, "ms": msg.ms, "rollback": msg.rollback})
	// The board now shows the store's own truth, whichever reload delivered
	// it — the rollback window closes and nothing is left unread. Cleared HERE
	// rather than where the reload was fired: a reload that never applies (the
	// in-flight guard above, or an error) still owes the board a re-read.
	m.rollingBack = false
	m.clearUnread()
	switch {
	case msg.syncErr != nil:
		if moved != "" {
			m.fail("%s: %v · %s", label, msg.syncErr, moved)
		} else {
			m.fail("%s: %v", label, msg.syncErr)
		}
	case msg.label != "":
		line := fmt.Sprintf("%s · %dms", label, msg.ms)
		for _, part := range []string{msg.note, moved} {
			if part != "" {
				line += " · " + part
			}
		}
		m.note("%s", line)
	case moved != "" && !m.statusErr:
		// An unlabelled re-read (a write's reconcile) keeps the gesture's
		// own line; only a refusal nobody has read outranks the landing.
		m.note("%s · %s", m.status, moved)
	}
	m.closeGateRead()
	if orphaned != "" {
		// Last, so the label's line does not take it. What is on the row
		// and said nowhere else leads: an unread refusal — it may name the
		// file a refused $EDITOR save was kept in — or a sync's verdict.
		gone := orphaned + " left the board — the overlay closed"
		if m.statusErr || msg.note != "" {
			gone = m.status + " · " + gone
		}
		m.fail("%s", gone)
	}
	if id := m.selectAfterReload; id != "" {
		// Pin past any active filter: a card you just created must be under
		// the cursor even when the filter would hide it. Cleared only once
		// the card was actually FOUND — an unrelated reload landing first
		// (an explicit `r`, a sync) must not consume the pending selection
		// while the create's own snapshot is still on its way (t-74y3).
		if m.selectID(id, true) {
			m.selectAfterReload = ""
		}
	}
	// A held $EDITOR body replays now that the window is closed — after the
	// reload's own note, so "body updated" is what survives on the line.
	heldBody := m.releaseHeldBody()
	// The board changed under the matched set: ask the store for a fresh
	// verdict, no debounce — this is a reload, not a keystroke. The sweep's
	// previews are a read of the same store and go stale the same way.
	return tea.Batch(heldBody, m.requery(), m.sweepAfterWrite())
}

// releaseHeldBody replays a $EDITOR result that waited out the rollback
// window. Nil when nothing was held.
func (m *Model) releaseHeldBody() tea.Cmd {
	hb := m.heldBody
	if hb == nil {
		return nil
	}
	m.heldBody = nil
	return m.applyEditorBody(*hb)
}
