package furrowstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// refusingFurrow is a `furrow` that prints stderr and exits 3.
func refusingFurrow(t *testing.T, stderr string) *Store {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "furrow")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat >&2 <<'STDERR'\n"+stderr+"\nSTDERR\nexit 3\n"), 0o755); err != nil { //nolint:gosec // an executable stub is the point
		t.Fatal(err)
	}
	return &Store{c: &furrowClient{bin: bin, dir: dir, timeout: 5 * time.Second}}
}

// A failed sync says its notes, and what git printed, before the envelope. The
// adapter once read all of stderr as one JSON value, so those lines hid the
// kind and the paths, and the status row showed the raw text (t-m9es). The
// first two are a v12 furrow's own stderr, the messages shortened.
func TestSyncReadsTheEnvelopeAfterOtherStderrLines(t *testing.T) {
	for _, tc := range []struct{ name, stderr, kind, want string }{
		{
			"git's own lines, for a push the remote refused",
			`note: git push said:
remote: refused by policy: board is frozen
To ../remote.git
 ! [remote rejected] 26467de -> main (pre-receive hook declined)
error: failed to push some refs to '../remote.git'
{"error":{"kind":"git-failed","retryable":false,"exit":3,"message":"the remote refused the push by a rule of its own","details":{"command":"git push","stderr":"remote: refused by policy: board is frozen"}}}`,
			"git-failed",
			"the remote refused the push by a rule of its own (git-failed)",
		},
		{
			"a note about a pending body, for a conflict",
			"note: 1 body edit(s) left uncommitted — commit yours with `furrow sync --include-body <id>` (t-6ej44)\n" +
				`{"error":{"kind":"sync-conflict","retryable":false,"exit":3,"message":"pull --rebase hit conflicts","details":{"fields":{".furrow/tasks/t-a4s1x.json":["title"]},"paths":[".furrow/tasks/t-a4s1x.json"]}}}`,
			"sync-conflict",
			"conflicted paths: .furrow/tasks/t-a4s1x.json — pull --rebase hit conflicts (sync-conflict)",
		},
		{
			"the envelope alone",
			`{"error":{"kind":"sync-busy","message":"another sync is running"}}`,
			"sync-busy",
			"another sync is running (sync-busy)",
		},
		{
			"no envelope: the text as it is",
			"first line\nlast line",
			"",
			"furrow sync: first line\nlast line",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := refusingFurrow(t, tc.stderr).Sync()
			if err == nil {
				t.Fatal("a furrow that exits 3 must fail the sync")
			}
			var fe *furrowError
			kind := ""
			if errors.As(err, &fe) {
				kind = fe.Kind
			}
			if kind != tc.kind {
				t.Errorf("kind = %q, want %q", kind, tc.kind)
			}
			if err.Error() != tc.want {
				t.Errorf("Error() =\n %q\nwant\n %q", err, tc.want)
			}
		})
	}
}

// furrow's side of it: the envelope is the last line of a failed sync's stderr,
// under what git printed. The refusal is a hook in the remote, as a protected
// branch would refuse.
//
// bite-exempt: execs a real furrow binary and always skips where furrow is not
// on PATH — which is CI's bite job, so the gate can never judge it there
func TestContractARefusedPushCarriesTheEnvelope(t *testing.T) {
	p, dir := newLabProvider(t)
	remote := t.TempDir()
	lab(t, dir, "git", "init", "-q", "--bare", remote)
	lab(t, dir, "git", "config", "user.email", "lab@example.com")
	lab(t, dir, "git", "config", "user.name", "lab")
	lab(t, dir, "git", "remote", "add", "origin", remote)
	lab(t, dir, "git", "add", "-A")
	lab(t, dir, "git", "commit", "-q", "-m", "init")
	lab(t, dir, "git", "push", "-q", "-u", "origin", "HEAD")
	hook := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil { //nolint:gosec // git's own mode for hooks/
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'the board is frozen' >&2\nexit 1\n"), 0o755); err != nil { //nolint:gosec // git runs only an executable hook
		t.Fatal(err)
	}
	labAdd(t, dir, "push を断られる一枚")

	_, err := p.Sync()
	var fe *furrowError
	if !errors.As(err, &fe) || fe.Kind != "git-failed" {
		t.Fatalf("want a decoded git-failed, got %T %v", err, err)
	}
	if got := err.Error(); strings.Contains(got, "\n") || !strings.Contains(got, "the board is frozen") {
		t.Errorf("the error must be one line that holds the remote's reason, got %q", got)
	}
}
