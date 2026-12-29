#!/usr/bin/env bash
# The local mirror of CI (the hub go-ci reusable). Green here == green there.
#
# Two CI-only lint findings reached CI in one day (PR #8, #10) because a bare
# `golangci-lint run` uses the smaller default linter set; the same class then
# recurred as VERSION skew (local 2.6.2 vs CI v2.12.2 — six releases of rule
# additions). So scripts/lint.sh runs the CI invocation's linter list, byte for
# byte, with a golangci-lint that it builds at the version CI installs.
#
# Deliberate deltas from CI, named so "mirror" stays honest:
#   + gofmt guard        (CI has no format step; false-red only, cheap)
#   + -timeout 30m       (CI ends a test package after 10m, go's default)
#   - go-bite            (needs a BASE..HEAD pair; inherently CI-only)
#   - contract           (its pinned furrow; here a test takes the one on PATH)
#   - go-deadcode        (its script and its docs are in akira-toriyama/.github)
#   - linux+macos matrix (this box's OS only; ridge has no OS-conditional code)
set -euo pipefail
cd "$(dirname "$0")/.."
export GOTOOLCHAIN=local

go mod tidy -diff
go mod verify
go build ./...
go vet ./...
fmt_out="$(gofmt -l .)"
if [ -n "$fmt_out" ]; then
	printf '%s\n' "$fmt_out"
	echo "gofmt: files need formatting" >&2
	exit 1
fi
sh scripts/lint.sh
# internal/ui takes 5 to 8 minutes under -race on a Mac that other sessions
# share, and at a load of 70 it ran into the default limit of 10 (2026-12-29).
go test -race -timeout 30m ./...
