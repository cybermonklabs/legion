#!/usr/bin/env bash
# The live rig of checks k1, k2, k5 and k6 of the Verification document of Dispatch's Legion state
# snapshot: Dispatch records a Legion project from its daemon's first state message with no typed
# setting, logs a message it cannot record yet and catches up at the next whole read, and answers
# not configured for a project whose daemon publishes nothing (k1); reads a daemon that moved with
# no write, by snapshot (k2); keeps every move of a project whose address was typed across the
# release of Dispatch and the release of the daemon, retires that address, and states what PUT and
# DELETE of /legion/daemon override (k5); and keeps every move of a project more than 16 of whose
# messages passed the most it keeps waiting on the project's runner, a project whose typed address
# a held snapshot read retires and one it records over the bus (k6). Two more stages are the
# implementer's evidence: a Dispatch of the base commit takes a snapshot part a newer Dispatch asked
# for without losing a move (earlierDispatch), and reads an address this release retired after a
# rollback (rollback).
#
# The driver (packages/daemon/internal/daemon/legion_state_snapshot_live_test.go, built with `-tags
# e2e`) boots the real Dispatch server (envoy-dispatch) and a real Envoy listener of each build on
# the run's nats-server, and the daemon of this checkout in its own process; a daemon of the base
# commit runs in a process of the base commit's own build of the driver. Every program is built
# here first, one build at a time: envoy-dispatch and the listener of this checkout and of the base
# commit, the driver of this checkout, and the driver of the base commit, which is this checkout's
# driver file laid over a `git archive` of that commit, as hook-prompt-two-builds.sh --legacy-case
# lays its tests. Each check is a subtest; the run around the driver is lib/live-daemon-proof.sh's.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [LEGION_E2E_NATS_BIN=<nats-server>] \
#     bash scripts/e2e/legion-state-snapshot.sh [--base-commit <rev>] [--negative-controls]
#
# LEGION_TEST_PG_DSN is required and names a loopback PostgreSQL whose role may create and drop
# databases and which offers pgvector: every daemon and every Dispatch of the run gets a database
# of its own there, dropped on exit. lib/loopback-dsn.sh's guard refuses any other host with exit 2
# before anything is built. The nats-server is the run's own: LEGION_E2E_NATS_BIN's, or the pinned
# one installed with `go install`.
#
# --base-commit <rev> names the commit the base programs are built from. Without it the script
# fetches main by name (`jj git fetch --branch main` where the checkout is a jj repository, `git
# fetch origin main` otherwise) and takes `git merge-base HEAD origin/main`. It prints the commit it
# used. An empty <rev> is refused with exit 2.
#
# --negative-controls runs each check's negative control in place of the checks: k1 with Dispatch
# of the base commit (TESTP's board answers 404 LEGION_NOT_CONFIGURED and its log holds the drop of
# a state message of a project with no Legion setting), k2 with a setting that names the daemon's
# old port on Dispatch of the base commit (the whole read fails at the old port and the board does
# not show the move), k5 with TESTR's setting deleted before the Dispatch upgrade on the base
# build (the move made while TESTR's daemon is on the base build is missing from the rows), and k6
# with Dispatch of the base commit plus a log-only probe and TESTU's daemon of the base commit,
# TESTU's address typed, until the probe names more than 16 distinct TESTU messages past its waiting
# cap. Once the cursor and durable settle, that attempt's rows must miss moves from its own ordered
# input, with no extra or repeated moves. Each control passes only where its assertion fails as
# predicted, and the script prints the `CONTROL <check>` line naming the failure the driver saw.
#
# LEGION_STATE_SNAPSHOT_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# keeps this script's transcript (run.log) and the builds' output (builds.log), the run's
# (transcript.log), the driver's output (proof.log), one transcript of each stage (<check>-<name>.txt:
# every HTTP answer it read, the legion_observations rows of each project in order, and the lines of
# Dispatch's log it judged), each Dispatch's log (dispatch-<label>.log), each listener's
# (listener-<build>.log), each daemon's (daemon-<project>[-<build>].log), each base driver's
# process (host-<project>-base.log) and the nats-server's. Negative controls also keep base-sha.txt,
# base-log-only-probe.patch and base-build-command.txt: the base SHA, exact diagnostic diff and
# actual command that built the probed Dispatch. The run's last line is `legion state
# snapshot[ negative controls] e2e: PASS|FAIL …`.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
controls=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --base-commit takes the commit the base programs are built from" >&2
        exit 2
      fi
      base_commit=$2
      base_given=true
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      base_given=true
      shift
      ;;
    --negative-controls)
      controls=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --base-commit <rev> and --negative-controls" >&2
      exit 2
      ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "FAIL setup: --base-commit was given an empty commit; it takes the commit the base programs are built from" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestLegionStateSnapshotLive
driver_file=packages/daemon/internal/daemon/legion_state_snapshot_live_test.go
label='legion state snapshot'
slug=legion-state-snapshot
mode=checks
# The subtests the mode's run must pass, each `<check>/<name>`.
subtests=(
  k1/RecordsAProjectWithNoSetting
  k1/LogsAndCatchesUpAfterAnUnreachableSnapshot
  k1/ASilentProjectIsNotConfigured
  k2/ReadsAMovedDaemonWithNoWrite
  k5/KeepsEveryMoveAcrossBothUpgrades
  rollback/AnEarlierDispatchReadsARetiredAddress
  earlierDispatch/TakesASnapshotWithoutLosingAMove
  k6/KeepsEveryMoveBeyondTheWaitingCap
)
if [ "$controls" = true ]; then
  label='legion state snapshot negative controls'
  # A short slug: the run's work directory holds each daemon's state directory, whose worker-stream
  # socket path must stay under the 107 bytes a unix socket path holds.
  slug=legion-state-snapshot-nc
  mode=negative-controls
  subtests=(
    k1/BaseDispatchDropsAProjectWithNoSetting
    k2/BaseDispatchReadsTheOldPort
    k5/BaseBuildLosesAMoveOnceTheSettingIsDeleted
    k6/BaseBuildLosesMovesPastTheCap
  )
fi

# The script's own state, global because its EXIT trap reads it. builds holds the base tree and
# every program, and is removed on any exit.
builds=''
run_started=$SECONDS
evidence=${LEGION_STATE_SNAPSHOT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-evidence.XXXXXXXX")}
mkdir -p "$evidence"

# snapshot_cleanup removes the builds and prints the script's last line through lib/run-verdict.sh:
# PASS only for a script that reached run_end, its last statement, once every subtest passed. Its
# shape is lib/live-daemon-proof.sh's cleanup, which says why the verdict goes through fd 3.
snapshot_cleanup() {
  local status=$? verdict_status=0
  [ -z "$builds" ] || rm -rf "$builds"
  { (run_verdict "$status" \
    "$label e2e: PASS in $((SECONDS - run_started))s (evidence: $evidence)" \
    "$label e2e: FAIL at $check after $((SECONDS - run_started))s (evidence: $evidence)") 2>&3 ||
    verdict_status=$?; } 3>&2 2>/dev/null
  transcript_close
  exit "$verdict_status"
}
transcript_to "$evidence/run.log"
trap snapshot_cleanup EXIT
echo "evidence: $evidence"

begin prerequisites
require_test_pg_dsn go git tar awk python3
note "go $(go version | awk '{print $3}'), store LEGION_TEST_PG_DSN (set; not printed), mode $mode"
pass

begin base-commit
if [ -z "$base_commit" ]; then
  if command -v jj >/dev/null && [ -d "$root/.jj" ]; then
    (cd "$root" && jj git fetch --branch main) >"$evidence/fetch.log" 2>&1 ||
      fail "jj git fetch --branch main failed; see $evidence/fetch.log"
  else
    git -C "$root" fetch --quiet --no-tags origin main:refs/remotes/origin/main >"$evidence/fetch.log" 2>&1 ||
      fail "git fetch origin main failed; see $evidence/fetch.log"
  fi
  base_commit=$(git -C "$root" merge-base HEAD origin/main) || fail "git merge-base HEAD origin/main named no commit"
  note "fetched main by name; the merge base of HEAD and origin/main is the base commit"
fi
base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
  refuse "--base-commit '$base_commit' names no commit of this repository"
note "base commit $base_sha; this checkout $(git -C "$root" rev-parse HEAD)"
pass

begin builds
builds=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-builds.XXXXXXXX")
mkdir "$builds/base"
git -C "$root" archive "$base_sha" | tar -x -C "$builds/base" || fail "could not take the tree of $base_sha"
cp "$root/$driver_file" "$builds/base/$driver_file" || fail "could not lay $driver_file over the tree of $base_sha"
note "the tree of $base_sha in $builds/base, with this checkout's $driver_file laid over it"
if [ "$controls" = true ]; then
  probe=$evidence/base-log-only-probe.patch
  printf '%s\n' "$base_sha" >"$evidence/base-sha.txt"
  python3 - "$builds/base" "$probe" <<'PY' || fail "the base layout does not support the log-only probe"
import difflib
from pathlib import Path
import sys

name = "packages/envoy/internal/dispatch/legion/intake.go"
before = (Path(sys.argv[1]) / name).read_text()
ack = "\tm.Ack()\n\tif attempt.released {\n"
branch = (
    "\tcase outcomeCrowded:\n"
    '\t\tin.reportEvery(crowdedLine, message.Project, append(sequences, "reason", attempt.reason)...)\n'
    "\tcase outcomeUnfollowed:\n"
)
if before.count(ack) != 1 or before.count(branch) != 1 or before.index(ack) > before.index(branch):
    sys.exit(f"{name}: unsupported base layout; need one exact crowded branch after its acknowledgement")
probe = (
    '\t\tin.logger().Info("legion live rig: a state message was acknowledged past its project\'s waiting cap", '
    '"project", message.Project, "streamSeq", attempt.seq)\n'
)
after = before.replace(branch, branch.replace("\tcase outcomeCrowded:\n", "\tcase outcomeCrowded:\n" + probe, 1), 1)
Path(sys.argv[2]).write_text("".join(difflib.unified_diff(
    before.splitlines(keepends=True), after.splitlines(keepends=True), f"a/{name}", f"b/{name}",
)))
PY
  GIT_CEILING_DIRECTORIES="$builds" git -C "$builds/base" apply --verbose <"$probe" ||
    fail "could not apply the log-only probe to the archived base"
  note "base commit plus a log-only probe: $base_sha; exact applied diagnostic diff: $probe"
fi
# One build at a time, two packages at a time inside it, and every path trimmed, so the base tree's
# packages that this checkout did not change come from the build cache rather than being compiled
# again under the tree's own directory.
export GOFLAGS='-p=2 -trimpath'
build_envoy() { # TREE COMMAND OUT
  local began=$SECONDS command
  if [ "$controls" = true ] && [ "$1" = "$builds/base" ] && [ "$2" = ./cmd/dispatch ]; then
    printf -v command 'GOFLAGS=%q go -C %q build -o %q %q' "$GOFLAGS" "$1/packages/envoy" "$3" "$2"
    printf '%s\n' "$command" >"$evidence/base-build-command.txt"
    note "base commit plus a log-only probe build command: $command"
  fi
  go -C "$1/packages/envoy" build -o "$3" "$2" >>"$evidence/builds.log" 2>&1 ||
    fail "go build $2 in $1/packages/envoy failed; see $evidence/builds.log"
  note "built $(basename "$3") from $1/packages/envoy ($2) in $((SECONDS - began))s"
}
build_driver() { # TREE OUT
  # build_daemon_driver builds from root's packages/daemon; a local root names TREE to it alone.
  local began=$SECONDS root=$1
  build_daemon_driver "$2" >>"$evidence/builds.log" 2>&1 ||
    fail "the driver did not build in $1/packages/daemon; see $evidence/builds.log"
  note "built $(basename "$2") from $1/packages/daemon with -tags e2e in $((SECONDS - began))s"
}
build_envoy "$root" ./cmd/dispatch "$builds/dispatch-head"
build_envoy "$root" ./cmd/listener "$builds/listener-head"
build_driver "$root" "$builds/head.test"
build_envoy "$builds/base" ./cmd/dispatch "$builds/dispatch-base"
build_envoy "$builds/base" ./cmd/listener "$builds/listener-base"
build_driver "$builds/base" "$builds/base.test"
unset GOFLAGS
pass

# The run is lib/live-daemon-proof.sh's, in a subshell of its own: live_daemon_proof ends the shell
# it runs in, and its EXIT trap and its end mark are that subshell's, so this script reads its
# proof.log afterwards for each subtest's own result. A proof.log an earlier run left in the
# evidence directory is removed first, so only this run's subtests are read.
rm -f "$evidence/proof.log"
export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_SNAPSHOT_MODE="$mode" \
  LEGION_E2E_SNAPSHOT_DISPATCH_HEAD="$builds/dispatch-head" LEGION_E2E_SNAPSHOT_DISPATCH_BASE="$builds/dispatch-base" \
  LEGION_E2E_SNAPSHOT_LISTENER_HEAD="$builds/listener-head" LEGION_E2E_SNAPSHOT_LISTENER_BASE="$builds/listener-base" \
  LEGION_E2E_SNAPSHOT_BASE_DRIVER="$builds/base.test" LEGION_E2E_SNAPSHOT_BASE_ROOT="$builds/base"
set +e
(
  set -e
  live_daemon_proof "$label driver" "$slug" "$test_name" "$evidence" 60m "$builds/head.test"
)
status=$?
set -e
# A refusal of the caller's input inside the run is this script's refusal too; its own line is in
# the run's transcript.
if [ "$status" -eq 2 ]; then
  check=run
  exit 2
fi

begin results
[ -f "$evidence/proof.log" ] || fail "the run wrote no proof.log; see $evidence/transcript.log"
missed=0
for subtest in "${subtests[@]}"; do
  line=$(grep -m1 -E "^[[:space:]]*--- (PASS|FAIL|SKIP): $test_name/$subtest \(" "$evidence/proof.log") ||
    line="no result: the run ended before it"
  note "$subtest: ${line#"${line%%[![:space:]]*}"}"
  case "$line" in
    *"--- PASS: "*) ;;
    *) missed=$((missed + 1)) ;;
  esac
done
if [ "$controls" = true ]; then
  for check_id in k1 k2 k5 k6; do
    if line=$(grep -m1 "^CONTROL $check_id " "$evidence/proof.log"); then
      note "$line"
    else
      note "CONTROL $check_id: the driver printed no observed failure"
      missed=$((missed + 1))
    fi
  done
fi
note "each stage's transcript: $evidence/<check>-<name>.txt"
[ "$status" -eq 0 ] || fail "the driver's run failed; see $evidence/proof.log"
[ "$missed" -eq 0 ] || fail "$missed of the subtests or controls above did not pass"
pass
run_end
