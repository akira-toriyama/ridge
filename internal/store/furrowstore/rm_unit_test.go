package furrowstore

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/ridge/internal/board"
)

// The argv both commands compose, pinned without a binary: the flags, the
// `--` fence before every positional, and duplicates collapsed in order.
func TestRmArgvFencesTheIDsAndCollapsesDuplicates(t *testing.T) {
	args, unique := rmArgs([]string{"t-a", "t-a", "t-b"}, board.RemoveOptions{Force: true, Apply: true})
	if want := []string{"rm", "--json", "--force", "--yes", "--", "t-a", "t-b"}; !slices.Equal(args, want) {
		t.Errorf("rm argv = %q, want %q", args, want)
	}
	if want := []string{"t-a", "t-b"}; !slices.Equal(unique, want) {
		t.Errorf("unique = %q, want %q", unique, want)
	}
	if args, _ := rmArgs([]string{"t-a"}, board.RemoveOptions{}); !slices.Equal(args, []string{"rm", "--json", "--", "t-a"}) {
		t.Errorf("a plain dry run = %q", args)
	}
	if got := epicRmArgs("e-x", board.RemoveOptions{Force: true}); !slices.Equal(got, []string{"epic", "rm", "--json", "--force", "--", "e-x"}) {
		t.Errorf("epic rm argv = %q", got)
	}
}

// cannedFurrow is a `furrow` that prints one reply and exits 0, for the
// checks the adapter makes ON the reply — a real furrow cannot be made to
// answer a dry run with dry_run=false, or name fewer targets than asked.
func cannedFurrow(t *testing.T, stdout string) *Store {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "furrow")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat <<'JSON'\n"+stdout+"\nJSON\n"), 0o755); err != nil { //nolint:gosec // an executable stub is the point
		t.Fatal(err)
	}
	return &Store{c: &furrowClient{bin: bin, dir: dir, timeout: 5 * time.Second}}
}

// The whole report, pinned by a canned reply: a v11 `rm --force --json`
// (furrow `v11` ee510e4, ids renamed, task rows narrowed to the keys read)
// with a kept asset added by hand — the shape of furrow #345's
// `kept: [{name, held_by: [ids]}]`, which the lab did not produce.
func TestRmReplyDecodesTheWholeReportAssetsIncluded(t *testing.T) {
	p := cannedFurrow(t, `{"assets":{"copied":[],"deleted":["t-a-shot.png"],"kept":[{"name":"t-a-map.png","held_by":["t-d","e-x"]}]},"dry_run":true,"force":true,"references":{"deps":[{"from":"t-b","to":"t-a"}],"links":[{"from":"t-c","to":"t-a"}],"members":[],"epic_deps":[],"followers":[],"successors":[]},"tasks":[{"id":"t-a","title":"取り下げる","lane":"inbox","priority":100,"repeat":"FREQ=WEEKLY","due":"2027-03-31T14:59:59Z"}]}`)
	rep, err := p.Remove([]string{"t-a"}, board.RemoveOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || !rep.Force || len(rep.Tasks) != 1 || rep.Tasks[0].Repeat != "FREQ=WEEKLY" || rep.Tasks[0].Due.IsZero() {
		t.Errorf("report = %+v", rep)
	}
	if !slices.Equal(rep.References.Deps, []board.RefEdge{{From: "t-b", To: "t-a"}}) || !slices.Equal(rep.References.Links, []board.RefLink{{Body: "t-c", To: "t-a"}}) {
		t.Errorf("references = %+v", rep.References)
	}
	if !slices.Equal(rep.Assets.Deleted, []string{"t-a-shot.png"}) || len(rep.Assets.Kept) != 1 ||
		rep.Assets.Kept[0].Name != "t-a-map.png" || !slices.Equal(rep.Assets.Kept[0].HeldBy, []string{"t-d", "e-x"}) {
		t.Errorf("assets = %+v", rep.Assets)
	}
}

// The reply is held to the call: a dry run that says it applied, an apply
// that says it did not, a report naming fewer targets than asked, a box
// report naming another box — each refused rather than trusted.
func TestRmReplyIsHeldToTheCall(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		opts  board.RemoveOptions
		want  string
	}{
		{"a dry run claiming to have applied", `{"dry_run":false,"force":false,"tasks":[{"id":"t-a"}],"references":{}}`, board.RemoveOptions{}, "refusing to trust"},
		{"an apply claiming a dry run", `{"dry_run":true,"force":false,"tasks":[{"id":"t-a"}],"references":{}}`, board.RemoveOptions{Apply: true}, "refusing to trust"},
		{"fewer targets than asked", `{"dry_run":true,"force":true,"tasks":[{"id":"t-a"}],"references":{}}`, board.RemoveOptions{Force: true}, "names 1 of 2 targets"},
	} {
		p := cannedFurrow(t, tc.reply)
		ids := []string{"t-a"}
		if strings.Contains(tc.want, "of 2") {
			ids = []string{"t-a", "t-b"}
		}
		_, err := p.Remove(ids, tc.opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one saying %q", tc.name, err, tc.want)
		}
	}
	p := cannedFurrow(t, `{"dry_run":true,"force":true,"epics":[{"id":"e-other","title":"x"}],"references":{}}`)
	if _, err := p.EpicRemove("e-x", board.RemoveOptions{Force: true}); err == nil || !strings.Contains(err.Error(), "does not name e-x") {
		t.Errorf("a box report naming another box: err = %v", err)
	}
}

// The box's active flag rides the report (`epics[0].active: true` on the
// withdrawal of the active box — a v11 `epic rm --force --json`, furrow `v11`
// ee510e4, ids renamed, the epic row narrowed to the keys read), and the
// gate's slot warning reads it from there.
func TestEpicRmReplyCarriesTheActiveFlag(t *testing.T) {
	p := cannedFurrow(t, `{"assets":{"copied":[],"deleted":[],"kept":[]},"dry_run":true,"epics":[{"id":"e-x","title":"箱","active":true}],"force":true,"references":{"deps":[],"links":[],"members":[{"task":"t-a","epic":"e-x"}],"epic_deps":[],"followers":[],"successors":[]}}`)
	rep, err := p.EpicRemove("e-x", board.RemoveOptions{Force: true})
	if err != nil || rep.Epic == nil || !rep.Epic.Active || rep.Epic.Title != "箱" {
		t.Errorf("report = %+v, %v — want the active box as furrow reported it", rep, err)
	}
}
