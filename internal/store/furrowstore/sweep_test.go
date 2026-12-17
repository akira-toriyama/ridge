package furrowstore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/ridge/internal/board"
)

// labClose moves id to done and back-dates its closed stamp by days through
// the shard, the one way to age a task in a throwaway store: furrow stamps
// `closed` itself and has no flag to set it.
func labClose(t *testing.T, dir, id string, days int) {
	t.Helper()
	lab(t, dir, "furrow", "set", id, "--lane", "done")
	path := filepath.Join(dir, ".furrow", "tasks", id+".json")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is the throwaway store's own shard, built from t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	var shard map[string]any
	if err := json.Unmarshal(raw, &shard); err != nil {
		t.Fatal(err)
	}
	shard["closed"] = time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)
	out, err := json.MarshalIndent(shard, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The sweep contract against the real CLI: the archive dry-run names the
// aged done tasks and only them, tidy names the satisfied edges, the id-form
// archive moves exactly the list, the archive store lists them, unarchive
// brings one back, and tidy --done-deps prunes the class. Every shape the
// adapter decodes is pinned here.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
func TestContractSweepRoundTrip(t *testing.T) {
	p, dir := newLabProvider(t)
	old := labAdd(t, dir, "aged done")
	fresh := labAdd(t, dir, "fresh done")
	// The satisfied edge points at the FRESH one: a done task a staying task
	// still depends on is held back from the archive (furrow #440,
	// 2026-10-04 — `held` in the dry run, exit 2 `referenced` by id), so an
	// edge onto the aged task would leave nothing archivable.
	open := labAdd(t, dir, "open, waits on the fresh one", "--dep", fresh)
	labClose(t, dir, old, 60)
	lab(t, dir, "furrow", "set", fresh, "--lane", "done")

	s, err := p.SweepPreview()
	if err != nil {
		t.Fatal(err)
	}
	if s.OlderThanDays <= 0 {
		t.Errorf("older_than_days = %d, want furrow's config default echoed", s.OlderThanDays)
	}
	if len(s.Archivable) != 1 || s.Archivable[0].ID != old || s.Archivable[0].Closed.IsZero() {
		t.Fatalf("archivable = %+v, want the aged task alone", s.Archivable)
	}
	if len(s.DoneDeps) != 1 || s.DoneDeps[0].ID != open || strings.Join(s.DoneDeps[0].Deps, ",") != fresh {
		t.Errorf("done_deps = %+v, want %s → %s", s.DoneDeps, open, fresh)
	}
	if len(s.UnknownKeys) != 0 || len(s.Archived) != 0 {
		t.Errorf("unknown/archived = %d/%d, want empty on a fresh store", len(s.UnknownKeys), len(s.Archived))
	}

	// The id-form refusals reach the adapter as furrow's envelope, not as a
	// move: an open id, a missing id, and the empty list (refused before exec).
	if err := p.Archive([]string{open}); err == nil || !strings.Contains(err.Error(), "done-lane") {
		t.Errorf("archive of an open task = %v", err)
	}
	if err := p.Archive([]string{"t-zzzzz"}); err == nil || !strings.Contains(err.Error(), "not-found") {
		t.Errorf("archive of a missing id = %v", err)
	}
	if err := p.Archive(nil); err == nil || !strings.Contains(err.Error(), "empty id list") {
		t.Errorf("archive of nothing = %v", err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if p.Board().Task(old) == nil {
		t.Fatal("a refused archive moved something")
	}

	// The write: exactly the list, the fresh done task stays.
	if err := p.Archive([]string{old}); err != nil {
		t.Fatal(err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if p.Board().Task(old) != nil || p.Board().Task(fresh) == nil {
		t.Errorf("after archive: old on board=%v fresh on board=%v", p.Board().Task(old) != nil, p.Board().Task(fresh) != nil)
	}
	s, err = p.SweepPreview()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Archived) != 1 || s.Archived[0].ID != old || s.Archived[0].Title != "aged done" {
		t.Errorf("archived = %+v, want the retired task", s.Archived)
	}
	// Unarchive: a hot id is exit 2, a miss is exit 1 with nothing restored,
	// the real one comes back in the done lane with its stamp.
	if err := p.Unarchive([]string{fresh}); err == nil || !strings.Contains(err.Error(), "already on the hot board") {
		t.Errorf("unarchive of a hot task = %v", err)
	}
	if err := p.Unarchive([]string{old, "t-zzzzz"}); err == nil || !strings.Contains(err.Error(), "nothing was restored") {
		t.Errorf("unarchive with a miss = %v", err)
	}
	if err := p.Unarchive([]string{old}); err != nil {
		t.Fatal(err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if tk := p.Board().Task(old); tk == nil || tk.Status != "done" || tk.Closed.IsZero() {
		t.Errorf("restored = %+v, want back in done with its closed stamp", tk)
	}

	// The preview's pending (furrow v11's key; `changed` before) is what
	// Tidy reads to tell "nothing to prune" from "not applied": read under
	// the old key it is false forever, and a refused apply passes as done.
	var preview tidyJSON
	if err := json.Unmarshal(lab(t, dir, "furrow", "tidy", "--json"), &preview); err != nil {
		t.Fatal(err)
	}
	if !preview.Pending || preview.Applied || len(preview.DoneDeps) != 1 {
		t.Errorf("tidy preview = %+v, want pending with one done-dep edge", preview)
	}

	// Tidy: the class goes, updated does not move.
	before := p.Board().Task(open).Updated
	if err := p.Tidy(board.TidyDoneDeps); err != nil {
		t.Fatal(err)
	}
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if tk := p.Board().Task(open); len(tk.Deps) != 0 || !tk.Updated.Equal(before) {
		t.Errorf("after tidy: deps=%v updated moved=%v", tk.Deps, !tk.Updated.Equal(before))
	}
	if err := p.Tidy(board.TidyUnknownKeys); err != nil {
		t.Errorf("tidy --unknown-keys on a clean store = %v, want applied on an empty class", err)
	}
	s, _ = p.SweepPreview()
	if len(s.DoneDeps) != 0 {
		t.Errorf("done_deps after tidy = %+v", s.DoneDeps)
	}
	preview = tidyJSON{}
	if err := json.Unmarshal(lab(t, dir, "furrow", "tidy", "--json"), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Pending {
		t.Errorf("tidy preview after the prune = %+v, want nothing pending", preview)
	}
}
