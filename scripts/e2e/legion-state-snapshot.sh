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
# The driver (the files of packages/daemon/internal/daemon that driver_files names, built with
# `-tags e2e`) boots the real Dispatch server (envoy-dispatch) and a real Envoy listener of each
# build on the run's nats-server, and the daemon of this checkout in its own process; a daemon of
# the base commit runs in a process of the base commit's own build of the driver. Every program is
# built here first, one build at a time: envoy-dispatch and the listener of this checkout and of
# the base commit, the driver of this checkout, and the driver of the base commit, which is this
# checkout's driver files laid over a `git archive` of that commit, as hook-prompt-two-builds.sh
# --legacy-case lays its tests. Each check is a subtest; the run around the driver is
# lib/live-daemon-proof.sh's.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [LEGION_E2E_NATS_BIN=<nats-server>] \
#     bash scripts/e2e/legion-state-snapshot.sh [--base-commit <rev>] [--negative-controls | --address-fallback]
#
# LEGION_TEST_PG_DSN is required and names a loopback PostgreSQL whose role may create and drop
# databases and which offers pgvector: every daemon and every Dispatch of the run gets a database
# of its own there, dropped on exit. lib/loopback-dsn.sh's guard refuses any other host with exit 2
# before anything is built. The nats-server is the run's own: LEGION_E2E_NATS_BIN's, or the pinned
# one installed with `go install`.
#
# --base-commit <rev> names the commit the base programs are built from: a commit of this checkout,
# or a full SHA the script fetches from origin where the checkout lacks it. Without it the script
# reads the merge base of HEAD with main from GitHub's anonymous compare, and fetches that commit
# where the checkout lacks it (lib/merge-base.sh), as the other two-build scripts do; a HEAD GitHub
# does not hold needs --base-commit. It prints the commit it used. An empty <rev> is refused with
# exit 2, and so is a <rev> that names no local commit and is no full SHA.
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
# --address-fallback runs, in place of the checks, the two tests of the address read Dispatch makes
# where no daemon accepts its snapshot request, each in a run of its own:
# TestLegionStateSnapshotAddressFallbackListenerCutLive, in which the listener of TESTR's daemon of
# this checkout is cut while its state lane holds three moves, so the daemon's observed view must
# refuse that read with 503 rather than answer a body ahead of the lane, and every move must be
# recorded once the listener is back; and TestLegionStateSnapshotAddressFallbackListenerUpLive, its
# control, the same steps with the listener reachable.
#
# LEGION_STATE_SNAPSHOT_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# keeps this script's transcript (run.log) and the builds' output (builds.log), the run's
# (transcript.log), the driver's output (proof.log), one transcript of each stage (<check>-<name>.txt:
# every HTTP answer it read, the legion_observations rows of each project in order, and the lines of
# Dispatch's log it judged), each Dispatch's log (dispatch-<label>.log), each listener's
# (listener-<build>.log), each daemon's (daemon-<project>[-<build>].log), each base driver's
# process (host-<project>-base.log) and the nats-server's. Negative controls also keep base-sha.txt,
# base-log-only-probe.patch and base-build-command.txt: the base SHA, exact diagnostic diff and
# actual command that built the probed Dispatch. --address-fallback keeps each test's run, from its
# transcript.log on, in a directory of the test's name. The run's last line is `legion state
# snapshot[ negative controls| address fallback] e2e: PASS|FAIL …`.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
controls=false
fallback=false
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
    --address-fallback)
      fallback=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --base-commit <rev>, and --negative-controls or --address-fallback" >&2
      exit 2
      ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "FAIL setup: --base-commit was given an empty commit; it takes the commit the base programs are built from" >&2
  exit 2
fi
if [ "$controls" = true ] && [ "$fallback" = true ]; then
  echo "FAIL setup: --negative-controls and --address-fallback each run in place of the checks; give one of them" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"

daemon_dir=packages/daemon/internal/daemon
# The driver's files, which the base's tree takes from this checkout as they are. The base driver's
# process only hosts a daemon (TestLegionStateSnapshotLive), so the address fallback's tests
# (legion_state_snapshot_fallback_live_test.go) are no part of the base driver and stay out of the
# base.
driver_files=(
  legion_state_snapshot_live_test.go
  legion_state_snapshot_dispatch_live_test.go
  legion_state_snapshot_lane_live_test.go
  legion_state_snapshot_checks_live_test.go
  legion_state_snapshot_k6_live_test.go
  legion_state_snapshot_controls_live_test.go
  legion_state_snapshot_daemons_live_test.go
)
label='legion state snapshot'
slug=legion-state-snapshot
mode=checks
# The tests the mode runs, each in a run of its own, and the subtests each must pass, each
# `<check>/<name>`.
tests=(TestLegionStateSnapshotLive)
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
if [ "$fallback" = true ]; then
  label='legion state snapshot address fallback'
  # A short slug, for the reason above.
  slug=legion-state-snapshot-af
  tests=(TestLegionStateSnapshotAddressFallbackListenerCutLive TestLegionStateSnapshotAddressFallbackListenerUpLive)
  subtests=(
    fallback/BaseSetup
    fallback/TakeOverWithTheListener
  )
fi

# The script's own state, in lib/live-daemon-proof.sh's globals, since that file's cleanup is this
# script's EXIT trap as it is a run's: it removes work, here the directory that holds the base tree
# and every program, and prints the script's last line through lib/run-verdict.sh from
# proof_label, started, check and evidence, PASS only for a script that reached run_end, its last
# statement, once every subtest passed. Each run of a test is a subshell of its own, whose state
# and trap are that subshell's.
proof_label=$label
started=$SECONDS
evidence=${LEGION_STATE_SNAPSHOT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-evidence.XXXXXXXX")}
mkdir -p "$evidence"
transcript_to "$evidence/run.log"
trap cleanup EXIT
echo "evidence: $evidence"

begin prerequisites
tools=(go git tar awk python3)
[ "$base_given" = true ] || tools+=(curl jq)
require_test_pg_dsn "${tools[@]}"
note "go $(go version | awk '{print $3}'), store LEGION_TEST_PG_DSN (set; not printed), mode $mode, tests ${tests[*]}"
pass

begin base-commit
if [ -z "$base_commit" ]; then
  head=$(git -C "$root" rev-parse HEAD) || fail "could not read HEAD"
  compared=$(curl -sS --max-time 60 -o "$evidence/compare.json" -w '%{http_code}' \
    -H 'Accept: application/vnd.github+json' "https://api.github.com/repos/cybermonklabs/legion/compare/main...$head") ||
    fail "could not read GitHub's compare of main...$head"
  base_commit=$(merge_base_sha "$compared" "$evidence/compare.json") ||
    fail "GitHub's compare of main...$head gave no usable merge base; a HEAD GitHub does not hold needs --base-commit"
  [ "$base_commit" != "$head" ] || refuse "$head is its own merge base with main; name the base commit with --base-commit"
  note "GitHub's compare of main...$head names the merge base"
fi
if ! base_sha=$(git -C "$root" rev-parse --verify --end-of-options "$base_commit^{commit}" 2>/dev/null); then
  [[ $base_commit =~ ^[0-9a-f]{40}$ ]] || refuse "--base-commit '$base_commit' names no commit of this repository and is no full SHA to fetch"
  fetch_base_commit "$root" "$base_commit" >"$evidence/fetch.log" 2>&1 || fail "could not fetch $base_commit from origin; see $evidence/fetch.log"
  base_sha=$base_commit
fi
note "base commit $base_sha; this checkout $(git -C "$root" rev-parse HEAD)"
pass

begin builds
builds=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-builds.XXXXXXXX")
work=$builds
mkdir "$builds/base"
git -C "$root" archive "$base_sha" | tar -x -C "$builds/base" || fail "could not take the tree of $base_sha"
for file in "${driver_files[@]}"; do
  cp "$root/$daemon_dir/$file" "$builds/base/$daemon_dir/$file" ||
    fail "could not lay $daemon_dir/$file over the tree of $base_sha"
done
note "the tree of $base_sha in $builds/base, with this checkout's driver files (${driver_files[*]}) laid over it"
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

# Each run is lib/live-daemon-proof.sh's, in a subshell of its own: live_daemon_proof ends the shell
# it runs in, and its EXIT trap and its end mark are that subshell's, so this script reads its
# proof.log afterwards for each subtest's own result. A mode of one test keeps its run in the
# evidence directory itself, and a mode of several keeps each in a directory of the test's name. A
# proof.log an earlier run left there is removed first, so only this run's subtests are read.
export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_SNAPSHOT_MODE="$mode" \
  LEGION_E2E_SNAPSHOT_DISPATCH_HEAD="$builds/dispatch-head" LEGION_E2E_SNAPSHOT_DISPATCH_BASE="$builds/dispatch-base" \
  LEGION_E2E_SNAPSHOT_LISTENER_HEAD="$builds/listener-head" LEGION_E2E_SNAPSHOT_LISTENER_BASE="$builds/listener-base" \
  LEGION_E2E_SNAPSHOT_BASE_DRIVER="$builds/base.test" LEGION_E2E_SNAPSHOT_BASE_ROOT="$builds/base"
# proof_dir TEST prints the directory TEST's run keeps its evidence in.
proof_dir() {
  if [ "${#tests[@]}" -eq 1 ]; then
    printf '%s\n' "$evidence"
  else
    printf '%s\n' "$evidence/$1"
  fi
}
declare -A run_status
for test_name in "${tests[@]}"; do
  dir=$(proof_dir "$test_name")
  mkdir -p "$dir"
  rm -f "$dir/proof.log"
  set +e
  (
    set -e
    live_daemon_proof "$label driver" "$slug" "$test_name" "$dir" 60m "$builds/head.test"
  )
  run_status[$test_name]=$?
  set -e
  # A refusal of the caller's input inside a run is this script's refusal too; its own line is in
  # the run's transcript.
  if [ "${run_status[$test_name]}" -eq 2 ]; then
    check=run
    exit 2
  fi
done

begin results
missed=0
for test_name in "${tests[@]}"; do
  dir=$(proof_dir "$test_name")
  [ -f "$dir/proof.log" ] || fail "the run of $test_name wrote no proof.log; see $dir/transcript.log"
  for subtest in "${subtests[@]}"; do
    line=$(grep -m1 -E "^[[:space:]]*--- (PASS|FAIL|SKIP): $test_name/$subtest \(" "$dir/proof.log") ||
      line="no result: the run ended before it"
    note "$test_name/$subtest: ${line#"${line%%[![:space:]]*}"}"
    case "$line" in
      *"--- PASS: "*) ;;
      *) missed=$((missed + 1)) ;;
    esac
  done
  if [ "${run_status[$test_name]}" -ne 0 ]; then
    note "$test_name: the driver's run failed; see $dir/proof.log"
    missed=$((missed + 1))
  fi
done
if [ "$controls" = true ]; then
  # The controls' mode runs one test, whose driver prints every CONTROL line.
  controls_log="$(proof_dir "${tests[0]}")/proof.log"
  for check_id in k1 k2 k5 k6; do
    if line=$(grep -m1 "^CONTROL $check_id " "$controls_log"); then
      note "$line"
    else
      note "CONTROL $check_id: the driver printed no observed failure"
      missed=$((missed + 1))
    fi
  done
fi
note "each stage's transcript: <check>-<name>.txt in each run's evidence directory"
[ "$missed" -eq 0 ] || fail "$missed of the subtests, runs or controls above did not pass"
pass
run_end
