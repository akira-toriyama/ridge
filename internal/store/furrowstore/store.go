// Package furrowstore is the real store adapter: the ONLY place ridge execs
// the furrow binary. It speaks furrow's CLI/JSON contract — never furrow's Go
// packages (furrow's non-goals doc) — and assembles board.Board snapshots for
// the port.
package furrowstore

import (
	"github.com/akira-toriyama/ridge/internal/board"

	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Store is the real store client: every read and write shells out to
// the furrow binary and speaks its CLI/JSON contract (ridge never imports
// furrow's Go packages — that boundary is furrow's non-goals doc).
//
// It keeps the latest snapshot behind a mutex and swaps it wholesale on
// Reload; boards it has handed out are never mutated again, which is what
// makes the model's optimistic edits on the UI thread race-free.
type Store struct {
	c *furrowClient

	mu sync.Mutex
	b  *board.Board
	// dirty is every body PersistBody wrote in this process and no Sync has
	// committed since, each with the generation of its latest write (gen).
	// Sync's doc says why the adapter names them. Guarded by mu.
	dirty map[string]uint64
	gen   uint64
	// bodyPaths is the file of each record the last load saw, by id —
	// ReadBody's target. Swapped together with b.
	bodyPaths map[string]string
}

// New probes the store and performs the initial load, so a
// missing binary or an unreadable board fails at startup rather than at the
// first keypress.
func New(perf func(op string, d time.Duration)) (*Store, error) {
	c := newFurrowClient()
	c.perf = perf
	p := &Store{c: c}
	if err := p.Reload(); err != nil {
		return nil, err
	}
	return p, nil
}

// Board returns the current snapshot (board.Provider).
func (p *Store) Board() *board.Board {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.b
}

// Live is true: persists land in an external store (board.Provider).
func (p *Store) Live() bool { return true }

// Reload re-reads the store into a fresh board and swaps it in
// (board.Provider).
func (p *Store) Reload() error {
	b, paths, err := p.load()
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.b, p.bodyPaths = b, paths
	p.mu.Unlock()
	return nil
}

// ReadBody re-reads id's record from its file (board.Provider): one file, no
// furrow process. An id that load did not see is an error, spelled as
// memstore's — a record added since arrives with the next Reload, as its
// metadata does. A missing file reads empty, as the load reads it.
func (p *Store) ReadBody(id string) (string, error) {
	p.mu.Lock()
	path, ok := p.bodyPaths[id]
	p.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("unknown id %q", id)
	}
	body, err := readBodyFile(path)
	if err != nil {
		return "", fmt.Errorf("reading %s's record: %w", id, err)
	}
	return body, nil
}

// Sync is furrow's thin git wrapper: commit the board, pull --rebase, push
// (board.Provider), with every body this process wrote and no sync has
// committed since named by --include-body (Store.dirty). A bare `furrow sync`
// leaves a MODIFIED body for its author — a shared checkout never commits a
// co-located operator's WIP — unless furrow's own record says furrow wrote
// it. That record carries `edit --body`, so a bare sync publishes
// PersistBody's write too, but it is best-effort: a write furrow could not
// record stays pending, and furrow says so on stderr, which this adapter
// does not read on exit 0. Naming the body does not lean on the record:
// --include-body is the sanctioned "commit mine" flag, and on a body already
// clean it is a no-op (all three measured on a v11 build, da1de584). The set
// is per process: a body written in a session that never synced is left to
// furrow's record, and is reported pending where the record lacks it. The
// reply is `sync --json`'s progress; the ids it reports committed leave the
// set unless a write landed while furrow ran (forgetCommitted — a write inside
// furrow's own add→commit window is in the commit and stays named anyway,
// which costs a no-op --include-body per sync, never a body). Network-bound,
// so it gets its own generous deadline; the caller reloads afterwards to
// pick up whatever the pull brought in. On a non-zero exit the progress
// furrow still prints is not read (execute drops stdout with the error
// envelope), so a failed sync reports only its error and forgets nothing.
func (p *Store) Sync() (board.SyncReport, error) {
	named := p.dirtySnapshot()
	out, err := p.c.runTimeout("sync", 120*time.Second, syncArgs(named)...)
	if err != nil {
		return board.SyncReport{}, err
	}
	var prog syncProgressJSON
	if err := json.Unmarshal(out, &prog); err != nil {
		return board.SyncReport{}, fmt.Errorf("furrow sync: undecodable progress: %v", err)
	}
	p.forgetCommitted(named, prog.CommittedBodies)
	return prog.report(), nil
}

// noteDirty records a body this process just wrote, bumping its generation.
func (p *Store) noteDirty(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dirty == nil {
		p.dirty = map[string]uint64{}
	}
	p.gen++
	p.dirty[id] = p.gen
}

// dirtySnapshot copies the dirty set, id → generation, so Sync can tell a
// body it named from one rewritten while furrow ran.
func (p *Store) dirtySnapshot() map[string]uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]uint64, len(p.dirty))
	for id, g := range p.dirty {
		out[id] = g
	}
	return out
}

// forgetCommitted drops the ids furrow committed, unless a PersistBody
// landed after the snapshot: committed_bodies names what furrow committed at
// the sync's START, so that later write is not in the commit and stays
// named. A bare delete lost such a body for good (found by review).
func (p *Store) forgetCommitted(named map[string]uint64, committed []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range committed {
		if g, ok := named[id]; ok && p.dirty[id] == g {
			delete(p.dirty, id)
		}
	}
}

// syncArgs is `sync --json` with every named body as --include-body, sorted
// so the argv is stable.
func syncArgs(named map[string]uint64) []string {
	ids := make([]string, 0, len(named))
	for id := range named {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	args := []string{"sync", "--json"}
	for _, id := range ids {
		args = append(args, "--include-body", id)
	}
	return args
}

// syncProgressJSON is `furrow sync --json` (furrow's app.SyncProgress), the
// keys read; local_only is omitted when false and the three lists when empty.
// pending_stash entries are counted, not read.
type syncProgressJSON struct {
	Complete        bool              `json:"complete"`
	LocalOnly       bool              `json:"local_only"`
	CommittedBodies []string          `json:"committed_bodies"`
	PendingBodies   []string          `json:"pending_bodies"`
	PendingStash    []json.RawMessage `json:"pending_stash"`
}

func (s syncProgressJSON) report() board.SyncReport {
	return board.SyncReport{Complete: s.Complete, LocalOnly: s.LocalOnly, Committed: s.CommittedBodies, Pending: s.PendingBodies, Stash: len(s.PendingStash)}
}

// boardJSON is `furrow board --json`, the lane vocabulary and store pre-flight.
type boardJSON struct {
	Lanes     []string `json:"lanes"`
	NextLanes []string `json:"next_lanes"`
	Terminal  []string `json:"terminal"`
	DoneLane  string   `json:"done_lane"`
	// The lanes a start date says nothing in: [start].ignore_lanes, and the done
	// lane whatever that holds.
	StartIgnoreLanes []string `json:"start_ignore_lanes"`
	Writable         bool     `json:"writable"`
	SchemaState      string   `json:"schema_state"`
	Store            string   `json:"store"`
	// The epic half (furrow v12): the board's [epic.lanes] and the role of
	// each. epic_standing_lane is "" on a board without one.
	EpicLanes            []string `json:"epic_lanes"`
	EpicDefaultLane      string   `json:"epic_default_lane"`
	EpicActiveLane       string   `json:"epic_active_lane"`
	EpicStandingLane     string   `json:"epic_standing_lane"`
	EpicDoneLane         string   `json:"epic_done_lane"`
	EpicClosedLanes      []string `json:"epic_closed_lanes"`
	EpicMaxActivePerRepo int      `json:"epic_max_active_per_repo"`
	// Timezone is [due].timezone (furrow #330, v6.0.0): the IANA name of the
	// calendar a wall-clock --due binds in, "" when the board declares none.
	// zoneOf turns it into the board.Zone declaration.
	Timezone string `json:"timezone"`
}

// zoneOf is the board's calendar as furrow itself binds it: the IANA name
// loaded, or nil — the process zone — for a board declaring none ("") and for
// a name the host cannot load, furrow's fallback for that case too
// (config.go: "not a loadable IANA zone name; using the process zone").
func zoneOf(name string) *time.Location {
	if name == "" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}

// taskJSON is one `furrow ls --json` row. Timestamps are RFC3339 or null.
// The row names no body file: the prose is bodies/<id>.md in the store, a
// path the id decides (bodyPath).
type taskJSON struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Lane      string   `json:"lane"`
	Priority  int      `json:"priority"`
	Value     int      `json:"value"`
	Effort    int      `json:"effort"`
	Labels    []string `json:"labels"`
	Repos     []string `json:"repos"`
	Deps      []string `json:"deps"`
	Refs      []string `json:"refs"`
	Epic      string   `json:"epic"`
	Checklist []struct {
		Text string `json:"text"`
		Done bool   `json:"done"`
	} `json:"checklist"`
	Created *time.Time `json:"created"`
	Updated *time.Time `json:"updated"`
	Closed  *time.Time `json:"closed"`
	Start   *time.Time `json:"start"`
	Due     *time.Time `json:"due"`
	// Both null on a task that does not repeat; repeat decodes to "".
	Repeat       string     `json:"repeat"`
	RepeatAnchor *time.Time `json:"repeat_anchor"`
}

// repeatReportJSON is the `repeat_report` key a close's envelope carries when
// the task carried a rule: `done --json` and `set --lane <done> --json` put
// the same shape on the per-id envelope (`furrow done --help`). A null
// occurrence is what says the series ended: start and due are each null for an
// occurrence that carries no such date too. settled is null unless a bare-date
// series settled a later day than the closed occurrence's own.
type repeatReportJSON struct {
	Occurrence *string    `json:"occurrence"`
	Start      *time.Time `json:"start"`
	Due        *time.Time `json:"due"`
	Lapsed     int        `json:"lapsed"`
	Settled    *time.Time `json:"settled"`
}

func (r *repeatReportJSON) toReport() *board.RepeatReport {
	if r == nil {
		return nil
	}
	rep := &board.RepeatReport{Skipped: r.Lapsed, Start: fromPtr(r.Start), Due: fromPtr(r.Due), Settled: fromPtr(r.Settled)}
	if r.Occurrence != nil {
		rep.Created = *r.Occurrence
	}
	return rep
}

// epicJSON is one `furrow epic ls --all --json` row, and it doubles as the
// record `epic rm` prints — minus the computed keys (repos, slot_repos,
// progress, stuck, open_deps, waiting), which only the reads carry.
type epicJSON struct {
	ID        string              `json:"id"`
	Title     string              `json:"title"`
	Goal      string              `json:"goal"`
	Lane      string              `json:"lane"`
	Labels    []string            `json:"labels"`
	Repos     []string            `json:"repos"`
	SlotRepos []string            `json:"slot_repos"`
	Meta      map[string]metaText `json:"meta"`
	// closed is WHEN the epic entered a closed lane, null outside one. Whether
	// it is closed is the lane's to say.
	Closed  *time.Time `json:"closed"`
	Updated *time.Time `json:"updated"`
	// The row names no body file: the epic's prose is bodies/<e-id>.md, in
	// the directory a task's is in (bodyPath).
	Deps []string `json:"deps"`
	// open_deps is furrow-derived, like progress and stuck: the deps still
	// waiting, with deps on closed epics already resolved away ([] when none
	// remain). ridge never recomputes it.
	OpenDeps []string `json:"open_deps"`
	// progress.finished is the members in the done lane (EpicInfo.Done holds
	// it); furrow counts a member in a dropped lane in neither number.
	Progress struct {
		Finished int `json:"finished"`
		Total    int `json:"total"`
	} `json:"progress"`
	Stuck bool `json:"stuck"`
	// waiting is furrow-derived like stuck: null unless every unfinished
	// member waits and one of the dates they wait for is ahead.
	Waiting *epicWaitJSON `json:"waiting"`
}

// metaText is a meta value as `--meta key=<text>` takes it. A board types each
// key it defines (config.toml's [meta.<key>]), so a value is any JSON value: a
// string is its own text, and every other one is its JSON on one line.
type metaText string

// UnmarshalJSON reads a value of any of the types a board can give a key: one
// that is not a string must not fail the read of every epic.
func (m *metaText) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		*m = metaText(s)
		return nil
	}
	var line bytes.Buffer
	if err := json.Compact(&line, raw); err != nil {
		return err
	}
	*m = metaText(line.String())
	return nil
}

func metaTexts(meta map[string]metaText) map[string]string {
	out := make(map[string]string, len(meta))
	for k, v := range meta {
		out[k] = string(v)
	}
	return out
}

// epicWaitJSON is the `waiting {until, task}` pair on an epic row.
type epicWaitJSON struct {
	Until time.Time `json:"until"`
	Task  string    `json:"task"`
}

// toEpicInfo maps one row onto the port's entity, resolving its lane's roles
// against the board's vocabulary.
func (e epicJSON) toEpicInfo(rules board.EpicRules) board.EpicInfo {
	info := board.EpicInfo{
		ID: e.ID, Title: e.Title, Goal: e.Goal,
		Lane:   epicLaneOf(rules, e.Lane),
		Labels: e.Labels, Repos: e.Repos, SlotRepos: e.SlotRepos, Meta: metaTexts(e.Meta),
		ClosedAt: fromPtr(e.Closed),
		Updated:  fromPtr(e.Updated),
		Done:     e.Progress.Finished, Total: e.Progress.Total,
		Stuck: e.Stuck, Deps: e.Deps, OpenDeps: e.OpenDeps,
	}
	if e.Waiting != nil {
		info.WaitUntil, info.WaitTask = e.Waiting.Until, e.Waiting.Task
	}
	return info
}

// epicRulesFrom is the epic vocabulary as furrow's board JSON states it.
func epicRulesFrom(cfg boardJSON) board.EpicRules {
	closed := toSet(cfg.EpicClosedLanes)
	rules := board.EpicRules{MaxActivePerRepo: cfg.EpicMaxActivePerRepo}
	for _, name := range cfg.EpicLanes {
		rules.Lanes = append(rules.Lanes, board.EpicLane{
			Name:     name,
			Default:  name == cfg.EpicDefaultLane,
			Active:   name == cfg.EpicActiveLane,
			Standing: name == cfg.EpicStandingLane,
			Done:     name == cfg.EpicDoneLane,
			Closed:   closed[name],
		})
	}
	return rules
}

// epicLaneOf resolves a lane name to its roles. A name the board does not
// configure keeps the name and has none: furrow reads such an epic as open, in
// no role.
func epicLaneOf(rules board.EpicRules, name string) board.EpicLane {
	if l := rules.Lane(name); l != nil {
		return *l
	}
	return board.EpicLane{Name: name}
}

// wipDefaults renders the WIP budget on the lanes that have one — Projects #5
// parity, display-only. furrow itself has no WIP concept, so this lives here.
var wipDefaults = map[string]int{"ready": 2, "in-progress": 1}

// load runs the three reads concurrently — lane vocabulary, every task OPEN
// OR CLOSED (--all-repos lifts the repo scope: drafts are in, and
// Board.OpenMembers counts the same board-wide population furrow's
// open_members reads; --all adds the closed tasks a bare `ls` hides since
// furrow v11, or the done lane would read empty), every epic open or closed
// (--all again, and it is why board.Board carries two epic populations rather
// than one) — and assembles a Board. Measured on the real 914-task store: 63-77ms wall warm, 181ms cold,
// bodies included.
func (p *Store) load() (*board.Board, map[string]string, error) {
	var (
		cfg   boardJSON
		rows  []taskJSON
		boxes []epicJSON
		errs  [3]error
	)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		out, err := p.c.run("board", "board", "--json")
		if err == nil {
			err = json.Unmarshal(out, &cfg)
		}
		errs[0] = err
	}()
	go func() {
		defer wg.Done()
		out, err := p.c.run("ls", "ls", "--all-repos", "--all", "--json")
		if err == nil {
			err = json.Unmarshal(out, &rows)
		}
		errs[1] = err
	}()
	go func() {
		defer wg.Done()
		out, err := p.c.run("epic-ls", "epic", "ls", "--all-repos", "--all", "--json")
		if err == nil {
			err = json.Unmarshal(out, &boxes)
		}
		errs[2] = err
	}()
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, nil, err
		}
	}

	lanes, rules := lanesFrom(cfg), epicRulesFrom(cfg)

	tasks := make([]*board.Task, 0, len(rows))
	for _, r := range rows {
		t := &board.Task{
			ID:           r.ID,
			Title:        r.Title,
			Status:       r.Lane,
			Priority:     r.Priority,
			Value:        r.Value,
			Effort:       r.Effort,
			Labels:       r.Labels,
			Repos:        r.Repos,
			Deps:         r.Deps,
			Refs:         r.Refs,
			Epic:         r.Epic,
			Created:      fromPtr(r.Created),
			Updated:      fromPtr(r.Updated),
			Closed:       fromPtr(r.Closed),
			Start:        fromPtr(r.Start),
			Due:          fromPtr(r.Due),
			Repeat:       r.Repeat,
			RepeatAnchor: fromPtr(r.RepeatAnchor),
		}
		for _, c := range r.Checklist {
			t.Checklist = append(t.Checklist, board.ChecklistItem{Text: c.Text, Done: c.Done})
		}
		tasks = append(tasks, t)
	}
	paths := make(map[string]string, len(rows)+len(boxes))
	if err := readBodies(cfg.Store, rows, tasks, paths); err != nil {
		return nil, nil, err
	}

	epics := make([]board.EpicInfo, 0, len(boxes))
	for _, e := range boxes {
		epics = append(epics, e.toEpicInfo(rules))
	}
	if err := readEpicBodies(cfg.Store, boxes, epics, paths); err != nil {
		return nil, nil, err
	}

	// Declared with the snapshot it belongs to, on every load: a frame is a
	// function of the board's calendar, not the terminal's TZ (t-kt2h).
	board.SetZone(zoneOf(cfg.Timezone))
	return board.NewStoreBoard(lanes, tasks, rules, epics, cfg.Writable, cfg.SchemaState), paths, nil
}

// bodyPath is the file holding id's prose: bodies/<id>.md in the store
// `board --json` names, for a task and an epic alike. furrow v11 dropped the
// path from every row because the id decides it (furrow #619).
func bodyPath(store, id string) string {
	return filepath.Join(store, "bodies", id+".md")
}

// readBodyFile is furrow's own body read (fsstore LoadBody): a missing file
// is an empty body, any other failure is an error.
func readBodyFile(path string) (string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // bodies/<id>.md under the store furrow named
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// readBodies loads every task's prose eagerly. The peek/editor want content
// without a per-open stall — measured on the real 906-task store this is a
// handful of milliseconds, folded into the load that already runs off the UI
// thread. A file that exists and cannot be read is a loud error, not an empty
// peek; a missing one reads empty, as furrow reads it. paths records each
// id's file for ReadBody.
func readBodies(store string, rows []taskJSON, tasks []*board.Task, paths map[string]string) error {
	jobs := make([]bodyJob, 0, len(rows))
	for i, r := range rows {
		path := bodyPath(store, r.ID)
		paths[r.ID] = path
		jobs = append(jobs, bodyJob{path: path, dst: &tasks[i].Body})
	}
	return readBodyFiles(jobs, "a task body")
}

// readEpicBodies is readBodies for the epics: the same directory, read the
// same way.
func readEpicBodies(store string, boxes []epicJSON, epics []board.EpicInfo, paths map[string]string) error {
	jobs := make([]bodyJob, 0, len(boxes))
	for i, e := range boxes {
		path := bodyPath(store, e.ID)
		paths[e.ID] = path
		jobs = append(jobs, bodyJob{path: path, dst: &epics[i].Body})
	}
	return readBodyFiles(jobs, "an epic body")
}

// bodyJob is one prose file and the field it lands in.
type bodyJob struct {
	path string
	dst  *string
}

func readBodyFiles(jobs []bodyJob, what string) error {
	queue := make(chan bodyJob)
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				body, err := readBodyFile(j.path)
				if err != nil {
					select {
					case errCh <- err:
					default:
					}
					continue
				}
				*j.dst = body
			}
		}()
	}
	for _, j := range jobs {
		queue <- j
	}
	close(queue)
	wg.Wait()
	select {
	case err := <-errCh:
		return fmt.Errorf("reading %s: %w", what, err)
	default:
		return nil
	}
}

// lanesFrom is the lane vocabulary as furrow's board JSON states it. Next is
// next.lanes MINUS the terminal set: `furrow config set next.lanes` accepts a
// terminal lane (done, icebox, waiting) and the board JSON echoes it, but
// `furrow next` and `is:actionable` still skip every task in it (measured
// 2026-09-04). Copying next_lanes alone made a done task Actionable here —
// "▸ actionable" on the peek's meta line, the strip head and the graph node
// (the card marker reads done first since #82, so it never showed it).
func lanesFrom(cfg boardJSON) []board.Lane {
	inNext, inTerminal, noStart := toSet(cfg.NextLanes), toSet(cfg.Terminal), toSet(cfg.StartIgnoreLanes)
	lanes := make([]board.Lane, 0, len(cfg.Lanes))
	for _, name := range cfg.Lanes {
		lanes = append(lanes, board.Lane{
			Name:         name,
			Next:         inNext[name] && !inTerminal[name],
			Done:         name == cfg.DoneLane,
			Terminal:     inTerminal[name],
			StartIgnored: noStart[name],
			WIP:          wipDefaults[name],
		})
	}
	return lanes
}

func toSet(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func fromPtr(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// setEnvelope is one element of `furrow set --json`'s per-id envelope array,
// and `done --json`'s too — the two closes ridge issues answer with the same
// {before, after, changed, …} shape. Only the respace report and the series
// report matter here. Each renumbered entry is {id, from_priority,
// to_priority} — the neighbour and its old/new priority.
type setEnvelope struct {
	Renumbered []struct {
		ID string `json:"id"`
	} `json:"renumbered"`
	RepeatReport *repeatReportJSON `json:"repeat_report"`
}

// decodeSetEnvelopes reads one write's envelope array.
func decodeSetEnvelopes(what string, out []byte) ([]setEnvelope, error) {
	var envs []setEnvelope
	if err := json.Unmarshal(out, &envs); err != nil {
		return nil, fmt.Errorf("furrow %s: undecodable envelope: %v", what, err)
	}
	return envs, nil
}

// seriesOf is a one-id write's series report: the first envelope carrying
// one. Every write here names ONE id, so a second envelope with a report
// would be a contract change, not data.
func seriesOf(envs []setEnvelope) *board.RepeatReport {
	for _, e := range envs {
		if e.RepeatReport != nil {
			return e.RepeatReport.toReport()
		}
	}
	return nil
}

// PersistMove records an already-applied placement via `furrow set`
// (board.Provider).
func (p *Store) PersistMove(id, lane, beforeID, afterID string) (board.MoveReport, error) {
	args := []string{"set", id, "--lane", lane}
	switch {
	case beforeID != "":
		args = append(args, "--before", beforeID)
	case afterID != "":
		args = append(args, "--after", afterID)
	}
	args = append(args, "--json")
	out, err := p.c.run("set", args...)
	if err != nil {
		return board.MoveReport{}, err
	}
	envs, err := decodeSetEnvelopes("set", out)
	if err != nil {
		return board.MoveReport{}, err
	}
	rep := board.MoveReport{Repeat: seriesOf(envs)}
	for _, e := range envs {
		for _, r := range e.Renumbered {
			rep.Renumbered = append(rep.Renumbered, r.ID)
		}
	}
	return rep, nil
}

// PersistDone records an already-applied close via `furrow done`
// (board.Provider). --json is what makes the series report reachable: the
// plain form prints it as prose for a terminal, and this write's caller is
// the one that has to say "next due <day> (<id>)" on the status line.
func (p *Store) PersistDone(id string) (*board.RepeatReport, error) {
	out, err := p.c.run("done", "done", id, "--json")
	if err != nil {
		return nil, err
	}
	envs, err := decodeSetEnvelopes("done", out)
	if err != nil {
		return nil, err
	}
	return seriesOf(envs), nil
}

// PersistCheck records an already-applied checklist toggle via `furrow
// check` (board.Provider).
func (p *Store) PersistCheck(id string, i int, done bool) error {
	args := []string{"check", id, strconv.Itoa(i)}
	if !done {
		args = append(args, "--off")
	}
	_, err := p.c.run("check", args...)
	return err
}

// PersistBody records an already-applied body replacement via `furrow edit
// --body -`, the body on stdin — one write that replaces the file AND stamps
// the entity's `updated` (the direct file write this replaced left `updated`
// stale, so other machines' newness checks missed body edits). Two v5.0.0
// facts the caller leans on: an empty replacement — whitespace-only included,
// furrow trims first — is exit 2, mirrored upstream by Board.SetBody so it
// never queues; and furrow normalizes the tail (TrimRight of "\n" plus one —
// a missing final newline is added, trailing blank lines are collapsed), a
// drift from the optimistic bytes that the post-drain reconcile re-read
// converges.
func (p *Store) PersistBody(id, body string) error {
	if _, err := p.c.runStdin("edit-body", []byte(body), "edit", id, "--body", "-"); err != nil {
		return err
	}
	p.noteDirty(id)
	return nil
}

var _ board.Provider = (*Store)(nil)

// Query evaluates q via `furrow ls -q` (board.Provider). The whole grammar
// lives furrow-side; ridge passes the string through untouched, so the filter
// bar and `furrow ls` can never disagree about what a query means. The scope
// is load's (--all-repos --all): a query matches the closed tasks the board
// shows too.
func (p *Store) Query(q string) ([]string, error) {
	out, err := p.c.run("ls-q", "ls", "--all-repos", "--all", "-q", q, "--json")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("furrow ls -q: undecodable rows: %v", err)
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids, nil
}

// PersistFields records an already-applied metadata edit (board.Provider).
// Every field composes into ONE `furrow set` write: since furrow v11 the
// title, repos and refs are `set` flags too (`retitle`, `repo` and `ref` are
// gone).
func (p *Store) PersistFields(id string, patch board.FieldPatch) error {
	args := []string{"set", id}
	switch {
	case patch.Value == nil:
	case *patch.Value == 0:
		args = append(args, "--clear-value")
	default:
		args = append(args, "--value", strconv.Itoa(*patch.Value))
	}
	switch {
	case patch.Effort == nil:
	case *patch.Effort == 0:
		args = append(args, "--clear-effort")
	default:
		args = append(args, "--effort", strconv.Itoa(*patch.Effort))
	}
	for _, l := range patch.AddLabels {
		args = append(args, "--add-label", l)
	}
	for _, l := range patch.RmLabels {
		args = append(args, "--rm-label", l)
	}
	switch {
	case patch.Epic == nil:
	case *patch.Epic == "":
		// An empty value is exit 2 in v11, never a clear.
		args = append(args, "--clear-epic")
	default:
		args = append(args, "-e", *patch.Epic)
	}
	switch {
	case patch.Due == nil:
	case *patch.Due == "":
		args = append(args, "--clear-due")
	default:
		args = append(args, "--due", *patch.Due)
	}
	switch {
	case patch.Repeat == nil:
	case *patch.Repeat == "":
		args = append(args, "--clear-repeat")
	default:
		args = append(args, "--repeat", *patch.Repeat)
	}
	if patch.Title != nil {
		// One token, `--title=<title>`: the title is user free text, and in
		// the `=` form a leading `-` can never be read as a flag (a retitle
		// to "-foo" refused AFTER the board optimistically showed the
		// rename would be yanked by the rollback).
		args = append(args, "--title="+*patch.Title)
	}
	for _, r := range patch.AddRepos {
		args = append(args, "--add-repo", r)
	}
	for _, r := range patch.RmRepos {
		args = append(args, "--rm-repo", r)
	}
	// A ref rides as a flag VALUE, never as a positional, so a leading dash
	// cannot be read as a flag.
	for _, r := range patch.AddRefs {
		args = append(args, "--add-ref", r)
	}
	for _, r := range patch.RmRefs {
		args = append(args, "--rm-ref", r)
	}
	if len(args) == 2 {
		return nil
	}
	_, err := p.c.run("set-fields", args...)
	return err
}

// PersistNote records an already-applied note append via `furrow note`
// (board.Provider). The text is user free text behind `--`, like every other
// positional this adapter passes. Two furrow refusals are unreachable here
// because Board.AppendNote mirrors them before anything queues: empty text
// (exit 2), and a text of exactly `-` — furrow's read-from-stdin marker,
// which `--` does NOT neutralize; with this process's stdin on /dev/null it
// would come back "note text is empty" after the optimistic apply.
func (p *Store) PersistNote(id, text string) error {
	_, err := p.c.run("note", "note", id, "--", text)
	return err
}

// revisitRow is one `furrow revisit --json` row, narrowed to what the model
// keeps: the id and furrow's signals (kebab-case codes since v11). The rest
// of the row is the ls shape, which the Board() snapshot already holds.
type revisitRow struct {
	ID      string `json:"id"`
	Signals []struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	} `json:"signals"`
}

// Revisit evaluates `furrow revisit -q` over the whole board (board.Provider).
// --all-repos is load's: drafts surface regardless, and a repo-scoped read
// would hide the flagged tasks of every other repo the board carries.
func (p *Store) Revisit(q string) ([]board.Revisit, error) {
	args := []string{"revisit", "--all-repos", "--json"}
	if q != "" {
		args = append(args, "-q", q)
	}
	out, err := p.c.run("revisit", args...)
	if err != nil {
		return nil, err
	}
	var rows []revisitRow
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("furrow revisit: undecodable rows: %v", err)
	}
	res := make([]board.Revisit, 0, len(rows))
	for _, r := range rows {
		rv := board.Revisit{ID: r.ID}
		for _, x := range r.Signals {
			rv.Reasons = append(rv.Reasons, board.RevisitReason{Code: x.Code, Detail: x.Detail})
		}
		res = append(res, rv)
	}
	return res, nil
}

// PersistCheckAdd records an already-appended checklist item via `furrow
// check --add` (board.Provider).
func (p *Store) PersistCheckAdd(id, text string) error {
	_, err := p.c.run("check-add", "check", id, "--add", text)
	return err
}

// PersistCheckRm records an already-applied checklist deletion via `furrow
// check <i> --rm` (board.Provider).
func (p *Store) PersistCheckRm(id string, i int) error {
	_, err := p.c.run("check-rm", "check", id, strconv.Itoa(i), "--rm")
	return err
}

// PersistCheckReword records an already-applied checklist rewording via
// `furrow check <i> --reword` (board.Provider).
func (p *Store) PersistCheckReword(id string, i int, text string) error {
	_, err := p.c.run("check-reword", "check", id, strconv.Itoa(i), "--reword", text)
	return err
}

// PersistDepAdd records an already-applied dependency via `furrow set
// --add-dep` (board.Provider).
func (p *Store) PersistDepAdd(id, dep string) error {
	_, err := p.c.run("dep", "set", id, "--add-dep="+dep)
	return err
}

// PersistDepRm records an already-applied dependency removal via `furrow set
// --rm-dep` (board.Provider).
func (p *Store) PersistDepRm(id, dep string) error {
	_, err := p.c.run("dep-rm", "set", id, "--rm-dep="+dep)
	return err
}

//
// Store-first (board.Provider's epic family): nothing is applied locally, so
// these compose argv, run one furrow command and report its verdict. Every
// argv fact below was measured against the release
// .github/workflows/build.yml pins for the contract job — v4.0.0 originally,
// re-measured as the pin moved, and on a build of furrow's `v12` branch
// (6bf0604, then ed103b1d) for v12. Measure against the PIN, never
// `which furrow`: the two overtake each other in BOTH directions (a verb once
// landed in furrow two days after v4.0.0 shipped and sixteen before v5.0.0
// carried it; and on the day v5.0.0 shipped the
// workstation build was the OLDER one), and a flag that exists on only one of
// them is a green local test and a red contract job.

// epicEnvelope is the {before,after,changed} reply every epic mutation answers
// with: `epic done` with one, `epic move` with an array of them. Only
// `previous` and `open_members` are read: `after` would be a
// second, narrower source of truth for a board the next reload re-reads in
// full anyway.
type epicEnvelope struct {
	Previous *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"previous"`
	// open_members rides the reply of a write that closed the epic:
	// null decodes to a nil slice and [] to an empty one, which is the
	// distinction board.EpicMoveReport.LeftOpen is documented to carry.
	OpenMembers []epicOpenMemberJSON `json:"open_members"`
}

// epicOpenMemberJSON is one open_members row. repeat is "" for a member that
// does not recur, never absent.
type epicOpenMemberJSON struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Lane   string `json:"lane"`
	Repeat string `json:"repeat"`
}

func (env epicEnvelope) report() board.EpicMoveReport {
	return board.EpicMoveReport{Previous: env.previous(), LeftOpen: env.leftOpen()}
}

func (env epicEnvelope) previous() board.EpicPrevious {
	if env.Previous == nil {
		return board.EpicPrevious{}
	}
	return board.EpicPrevious{ID: env.Previous.ID, Title: env.Previous.Title}
}

func (env epicEnvelope) leftOpen() []board.EpicOpenMember {
	if env.OpenMembers == nil {
		return nil
	}
	out := make([]board.EpicOpenMember, len(env.OpenMembers))
	for i, m := range env.OpenMembers {
		out[i] = board.EpicOpenMember{ID: m.ID, Title: m.Title, Status: m.Lane, Repeat: m.Repeat}
	}
	return out
}

// EpicAdd creates a box via `furrow epic add` (board.Provider). The reply is
// ONE object shaped like an `epic ls` row, minus the computed keys.
func (p *Store) EpicAdd(title string, o board.EpicAddOptions) (string, error) {
	args := []string{"epic", "add", "--json"}
	if o.Goal != "" {
		args = append(args, "--goal", o.Goal)
	}
	for _, l := range o.Labels {
		args = append(args, "-l", l)
	}
	// `--` before the title, for the same reason `add` needs it:
	// a leading dash is read as a shorthand flag and refused (measured on
	// v4.0.0: exit 2, kind validation).
	args = append(args, "--", title)
	out, err := p.c.run("epic-add", args...)
	if err != nil {
		return "", err
	}
	return decodeAddReply("furrow epic add", out)
}

// EpicSet writes one metadata edit via `furrow epic set` (board.Provider).
func (p *Store) EpicSet(id string, patch board.EpicPatch) error {
	if patch.Empty() {
		return fmt.Errorf("nothing to set on %s", id)
	}
	args := []string{"epic", "set", id}
	if patch.Title != nil {
		args = append(args, "--title", *patch.Title)
	}
	switch {
	case patch.Goal == nil:
	case *patch.Goal == "":
		// An empty value is exit 2 in v11, never a clear.
		args = append(args, "--clear-goal")
	default:
		args = append(args, "--goal", *patch.Goal)
	}
	for _, l := range patch.AddLabels {
		args = append(args, "--add-label", l)
	}
	for _, l := range patch.RmLabels {
		args = append(args, "--rm-label", l)
	}
	// Sorted: map iteration is random, and a nondeterministic argv is a
	// nondeterministic golden test.
	for _, k := range sortedMetaKeys(patch.SetMeta) {
		args = append(args, "--meta", k+"="+patch.SetMeta[k])
	}
	for _, k := range patch.RmMeta {
		args = append(args, "--rm-meta", k)
	}
	_, err := p.c.run("epic-set", args...)
	return err
}

// EpicMove moves the box to a lane via `furrow epic move` (board.Provider). The
// note rides as `--note=<text>`, one token, so a leading dash stays text. The
// lane is one this board named, so it needs no fence of its own.
func (p *Store) EpicMove(id, lane, note string) (board.EpicMoveReport, error) {
	args := []string{"epic", "move", id, lane, "--json"}
	if note != "" {
		args = append(args, "--note="+note)
	}
	out, err := p.c.run("epic-move", args...)
	if err != nil {
		return board.EpicMoveReport{}, err
	}
	var envs []epicEnvelope
	if err := json.Unmarshal(out, &envs); err != nil {
		return board.EpicMoveReport{}, fmt.Errorf("furrow epic move: undecodable envelope: %v", err)
	}
	if len(envs) != 1 {
		return board.EpicMoveReport{}, fmt.Errorf("furrow epic move: %d envelopes for one epic", len(envs))
	}
	return envs[0].report(), nil
}

// EpicDone closes the box as finished via `furrow epic done` (board.Provider).
// It is the move to the board's done lane, answered with one bare envelope
// where `epic move` answers an array.
func (p *Store) EpicDone(id string) (board.EpicMoveReport, error) {
	out, err := p.c.run("epic-done", "epic", "done", id, "--json")
	if err != nil {
		return board.EpicMoveReport{}, err
	}
	var env epicEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		return board.EpicMoveReport{}, fmt.Errorf("furrow epic done: undecodable envelope: %v", err)
	}
	return env.report(), nil
}

// EpicDepAdd makes id wait on dep via `furrow epic set --add-dep`
// (board.Provider).
//
// The dep ref is user free text — furrow resolves an id, a unique prefix or a
// unique title substring — so it rides as one `--add-dep=<ref>` token: in the
// `=` form a ref beginning with a dash is the flag's value, never a flag of
// its own. furrow splits that value on a comma, so a title holding one is read
// as several refs.
func (p *Store) EpicDepAdd(id, dep string) error {
	_, err := p.c.run("epic-dep", "epic", "set", id, "--add-dep="+dep)
	return err
}

// EpicDepRm removes the edge via `furrow epic set --rm-dep` (board.Provider).
func (p *Store) EpicDepRm(id, dep string) error {
	_, err := p.c.run("epic-dep-rm", "epic", "set", id, "--rm-dep="+dep)
	return err
}

func sortedMetaKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// addRow is the one field Add needs back from `furrow add --json` (a single
// add answers with ONE object; only `add --batch` answers with an array).
// `epic add --json` answers the same way, so it decodes with this too.
type addRow struct {
	ID string `json:"id"`
}

// Add creates a task via `furrow add` (board.Provider), mapping the
// inherited context onto --lane/-l/-e/-r and the inline-token details onto
// --value/--effort/--due/--dep/--check/--ref.
func (p *Store) Add(title string, o board.AddOptions) (string, error) {
	if err := o.Validate(); err != nil {
		return "", err
	}
	args := []string{"add", "--json"}
	if o.Lane != "" {
		args = append(args, "--lane", o.Lane)
	}
	if o.Label != "" {
		args = append(args, "-l", o.Label)
	}
	if o.Epic != "" {
		args = append(args, "-e", o.Epic)
	}
	if o.Repo != "" {
		args = append(args, "-r", o.Repo)
	}
	if o.Draft {
		// Validate refused the Repo+Draft combination above, so this flag
		// never rides next to -r (furrow's own conflict refusal, exit 2).
		args = append(args, "--draft")
	}
	if o.Value != 0 {
		args = append(args, "--value", strconv.Itoa(o.Value))
	}
	if o.Effort != 0 {
		args = append(args, "--effort", strconv.Itoa(o.Effort))
	}
	if o.Due != "" {
		args = append(args, "--due", o.Due)
	}
	if o.Repeat != "" {
		args = append(args, "--repeat", o.Repeat)
	}
	for _, d := range o.Deps {
		args = append(args, "--dep", d)
	}
	for _, c := range o.Checks {
		args = append(args, "--check", c)
	}
	// --ref is a pflag StringArray since furrow #317 (measured on dev
	// 82b181b): every ref reaches the store verbatim, `,` and `"` included.
	for _, r := range o.Refs {
		args = append(args, "--ref", r)
	}
	// The title goes LAST, behind `--`: it is user free text and a leading
	// dash would otherwise be parsed as a flag and refused.
	args = append(args, "--", title)
	out, err := p.c.run("add", args...)
	if err != nil {
		return "", err
	}
	return decodeAddReply("furrow add", out)
}

// decodeAddReply extracts the invented id from an add's reply. The two
// failures are kept apart because their causes are different sides of the
// exec: undecodable bytes are furrow breaking JSON, while decodable JSON
// without an id (null, {}, an id-less envelope) is a reply SHAPE ridge does
// not expect — and folding them into one message printed the nil error as
// the cause: "undecodable reply: <nil>". The shape branch is defensive:
// measured on furrow dev (60074b8), both adds answer a bare row with an id
// on exit 0, and a non-zero exit never reaches this decode.
func decodeAddReply(what string, out []byte) (string, error) {
	var row addRow
	if err := json.Unmarshal(out, &row); err != nil {
		return "", fmt.Errorf("%s: undecodable reply: %v", what, err)
	}
	if row.ID == "" {
		return "", fmt.Errorf("%s: reply names no id: %s", what, trimReply(out, 120))
	}
	return row.ID, nil
}

// trimReply bounds raw exec output for an error message: first line only
// (a stray CR must not reach the terminal), capped in runes (titles in a
// reply are CJK — never cut bytes).
func trimReply(out []byte, limit int) string {
	s := strings.TrimSpace(string(out))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimRight(s[:i], "\r") + " …"
	}
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit]) + "…"
	}
	return s
}
