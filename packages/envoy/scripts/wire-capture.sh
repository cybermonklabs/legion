#!/usr/bin/env bash
# packages/envoy/scripts/wire-capture.sh
#
# The real-stack wire capture of the jetstream-api kept check:
#
#   wire-capture.sh --base <commit> --head <commit> --out <dir>
#
# It first runs the real-PostgreSQL cursor-statistics proofs (TestCursorStatisticsCountsOneQueryAndNoStreamReads
# and TestCursorStatisticsRefusesAResetTable), and fails the capture where either fails. It then builds
# envoy-listener, envoy-dispatch and natstail at each commit, envoy-catchup at both where the base
# carries packages/envoy/cmd/catchup, and wire-capture-migrate, a program that opens and migrates a
# Dispatch database exactly as envoy-dispatch's boot does, each commit in a worktree of its own under
# $TMPDIR and each program stamped with its commit as the image build stamps it
# (packages/envoy/docker/Dockerfile). TestCursorCreationProof then measures, on fresh databases, what
# each commit's migrations add to outbox_kept_expiry_cursor's statistics, from the migration files
# naming that table (cursor-migration.<side>.sql), into cursor-proof.json.
#
# It runs TestWireCapture from this checkout on those programs. The base runs on S1; both its stopped
# NATS store and its Dispatch database are copied. The base starts on that copy (xb) and the head on
# the original (x1), then the head runs the fixture on fresh S2. Output includes raw and normalized
# transcripts with each run's cursor statistics and stored messages, timer-traffic subsets, x0/xb/x1
# raw snapshots, the stream leader's first read past xb and the capture connection's INFO version
# (announcements.json), each STREAM.INFO byte reconciliation (<side>.stream-bytes.json), the exact
# snapshot projection paths, differences.json, program logs and go-test.log. The script prints every
# file and ends with `wire-capture: PASS` (exit 0) or `wire-capture: FAIL` (exit 1). Missing commits
# are fetched by whole id from github, if configured, or origin.
#
# envoy-dispatch's database is a database of the test's own on the PostgreSQL server
# LEGION_TEST_PG_DSN names; the NATS servers are the test's own, in its process. A builds Job gives
# the server (legion-remote-test.sh, "What every step gets"):
#
#   legion-remote-test.sh --ref <head> --title infra-8588-wire --out <log> \
#     --sh 'packages/envoy/scripts/wire-capture.sh --base <baseline> --head <commit> --out "$RUNNER_TEMP/wire"'
set -euo pipefail

usage() {
  echo "usage: wire-capture.sh --base <commit> --head <commit> --out <dir>" >&2
  exit 2
}

base=""
head=""
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --base | --head | --out)
      [ $# -ge 2 ] || usage
      case "$1" in
        --base) base="$2" ;;
        --head) head="$2" ;;
        --out) out="$2" ;;
      esac
      shift 2
      ;;
    *) usage ;;
  esac
done
{ [ -n "$base" ] && [ -n "$head" ] && [ -n "$out" ]; } || usage
if [ -z "${LEGION_TEST_PG_DSN:-}" ]; then
  echo "wire-capture: LEGION_TEST_PG_DSN names no PostgreSQL server for envoy-dispatch's database" >&2
  exit 2
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
envoy_dir="$(cd "$script_dir/.." && pwd)"
repo="$(git -C "$envoy_dir" rev-parse --show-toplevel)"
remote=origin
if git -C "$repo" remote get-url github >/dev/null 2>&1; then
  remote=github
fi

# resolve prints commit's whole id, fetching it first where the clone lacks it.
resolve() {
  local commit=$1
  if ! git -C "$repo" cat-file -e "$commit^{commit}" 2>/dev/null; then
    git -C "$repo" fetch --quiet --no-tags --depth=1 "$remote" "$commit" || return 1
  fi
  git -C "$repo" rev-parse --verify --quiet "$commit^{commit}"
}

# print_outputs prints each file of the output directory under its name.
print_outputs() {
  for file in "$out"/*; do
    [ -f "$file" ] || continue
    [ "$(basename "$file")" != go-test.log ] || continue
    printf '\n==== %s\n' "$(basename "$file")"
    cat "$file"
  done
  echo
}

fail() {
  echo "wire-capture: $1" >&2
  print_outputs
  echo "wire-capture: FAIL"
  exit 1
}

mkdir -p "$out"
out="$(cd "$out" && pwd)"
if ! (cd "$envoy_dir" && go test -count=1 -timeout 5m -v \
  -run '^(TestCursorStatisticsCountsOneQueryAndNoStreamReads|TestCursorStatisticsRefusesAResetTable)$' \
  ./internal/testnats/wirerecord/) >"$out/cursor-statistics-proof.log" 2>&1; then
  fail "the real-PostgreSQL cursor-statistics proof failed (cursor-statistics-proof.log)"
fi

base_commit="$(resolve "$base")" || fail "the base commit $base is neither in the clone nor fetched from $remote"
head_commit="$(resolve "$head")" || fail "the head commit $head is neither in the clone nor fetched from $remote"
catchup=no
if git -C "$repo" cat-file -e "$base_commit:packages/envoy/cmd/catchup/main.go" 2>/dev/null; then
  catchup=yes
  git -C "$repo" cat-file -e "$head_commit:packages/envoy/cmd/catchup/main.go" 2>/dev/null ||
    fail "the base $base_commit carries packages/envoy/cmd/catchup and the head $head_commit does not"
fi
echo "wire-capture: base $base_commit, head $head_commit, catch-up service: $catchup"

work="$(mktemp -d "${TMPDIR:-/tmp}/wire-capture.XXXXXX")"
cleanup() {
  git -C "$repo" worktree remove --force "$work/base-tree" >/dev/null 2>&1 || true
  git -C "$repo" worktree remove --force "$work/head-tree" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# cursor_migration writes every migration file of commit that names outbox_kept_expiry_cursor,
# each after a line naming it, so the two commits' texts compare byte for byte.
cursor_migration() {
  local side=$1 commit=$2 entry
  : >"$out/cursor-migration.$side.sql"
  while IFS= read -r entry; do
    printf -- '-- file: %s\n' "${entry#*:}" >>"$out/cursor-migration.$side.sql"
    git -C "$repo" show "$entry" >>"$out/cursor-migration.$side.sql" || return 1
  done < <(git -C "$repo" grep -l outbox_kept_expiry_cursor "$commit" -- packages/envoy/internal/dispatch/store/migrations | sort)
  [ -s "$out/cursor-migration.$side.sql" ]
}

# build builds side's programs at commit into $work/<side>-bins, in the worktree $work/<side>-tree.
# Each step's failure is returned, since a function called as a condition runs without set -e.
build() {
  local side=$1 commit=$2
  local tree="$work/$side-tree" bins="$work/$side-bins"
  local stamp="-X github.com/sjawhar/envoy/internal/buildversion.commit=$commit"
  echo "wire-capture: building the $side programs at $commit"
  git -C "$repo" worktree add --quiet --detach "$tree" "$commit" || return 1
  mkdir -p "$bins" "$tree/packages/envoy/cmd/wire-capture-migrate" || return 1
  cat >"$tree/packages/envoy/cmd/wire-capture-migrate/main.go" <<'EOF' || return 1
// Command wire-capture-migrate opens and migrates one Dispatch database as envoy-dispatch's boot
// does (cmd/dispatch, openDatabase), for scripts/wire-capture.sh's cursor creation proof.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: wire-capture-migrate <database-url>")
		os.Exit(2)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "open the database:", err)
		os.Exit(1)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "migrate the database:", err)
		os.Exit(1)
	}
}
EOF
  (
    cd "$tree/packages/envoy" &&
      go build -ldflags "$stamp" -o "$bins/envoy-listener" ./cmd/listener &&
      go build -ldflags "-X main.buildCommit=$commit $stamp" -o "$bins/envoy-dispatch" ./cmd/dispatch &&
      go build -ldflags "$stamp" -o "$bins/natstail" ./cmd/natstail &&
      go build -o "$bins/wire-capture-migrate" ./cmd/wire-capture-migrate &&
      if [ "$catchup" = yes ]; then go build -ldflags "$stamp" -o "$bins/envoy-catchup" ./cmd/catchup; fi
  )
}

build base "$base_commit" || fail "the base programs at $base_commit did not build"
build head "$head_commit" || fail "the head programs at $head_commit did not build"
cursor_migration base "$base_commit" || fail "the base commit holds no migration of outbox_kept_expiry_cursor"
cursor_migration head "$head_commit" || fail "the head commit holds no migration of outbox_kept_expiry_cursor"

export WIRE_CAPTURE_BASE_BINS="$work/base-bins" WIRE_CAPTURE_HEAD_BINS="$work/head-bins" \
  WIRE_CAPTURE_BASE_COMMIT="$base_commit" WIRE_CAPTURE_HEAD_COMMIT="$head_commit" WIRE_CAPTURE_OUT="$out" \
  WIRE_CAPTURE_RUN="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')" \
  WIRE_CAPTURE_CURSOR_PROOF="$out/cursor-proof.json" WIRE_CAPTURE_CURSOR_MIGRATIONS="$out"
if ! (cd "$envoy_dir" && go test -tags wirecapture -count=1 -timeout 10m -v -run '^TestCursorCreationProof$' ./scripts/wire-capture/) \
  >"$out/cursor-creation-proof.log" 2>&1; then
  fail "the cursor creation proof failed (cursor-creation-proof.log)"
fi

status=0
(
  cd "$envoy_dir"
  go test -tags wirecapture -count=1 -timeout 60m -v -run '^TestWireCapture$' ./scripts/wire-capture/
) 2>&1 | tee "$out/go-test.log" || status=1

print_outputs
if [ "$status" -eq 0 ]; then
  echo "wire-capture: PASS"
else
  echo "wire-capture: FAIL"
  exit 1
fi
