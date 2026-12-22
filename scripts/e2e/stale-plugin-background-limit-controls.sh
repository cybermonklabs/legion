#!/usr/bin/env bash
# The negative controls of the limit case of scripts/e2e/stale-plugin-background.sh, the live proof
# that a stale-plugin refresh held past `worker_background_hours` tells the held role's owner, once
# for the hold and once more for a waiting task that no telling named, once it has waited past the
# limit, while the held work goes on: its main run (`--part main`), made once for each arm below
# that the run makes, over a fixed side that lacks one part of that telling, must fail at the check
# that part holds, and at no check before it. Such an arm bites. A run that passes, that fails at
# another check, whose run is void, or that ends before its first check is no control.
# scripts/e2e/docs/stale-plugin-background-limit-controls.md says why each arm fails where it does.
# The arms of the rest of the main run are scripts/e2e/stale-plugin-background-controls.sh's.
#
# The arms, in the order they run, and the check each must fail at:
#   m-limit-silent  limit-told         the teller queues no telling
#   m-limit-kill    limit-child-alive  a hold past the limit lets the role's replacement through
#   m-limit-repeat  limit-told-once    a hold past the limit is told at every decision and sweep
# Each arm's fixed side is HEAD with the arm's one change applied: its control patch,
# lib/stale-plugin-control-<arm>.patch, a unified diff of the repository in `git diff`'s form, which
# the main script applies with `git apply` to its `git archive` of HEAD (`--control-patch <file>`).
# Each changed block of a patch is marked by a comment that opens `// Control arm <arm>:`. The
# inputs check refuses the run with exit 2, before anything is built, naming the patch and why:
# where a patch breaks the rule lib/stale-plugin-control-patch.sh's control_patch_paths holds it to
# (a diff of files under packages/daemon/ alone, renaming and copying none, since the fixed side's
# plugins are packed from the checkout and a hunk anywhere else would never reach the run), and
# where it does not apply cleanly to HEAD's tree (`git apply --cached --check` over an index of
# HEAD of this run's own): HEAD has moved the code the patch changes, so the patch is made again
# (edit that code in a checkout of HEAD, then
# `git diff -- packages/daemon > scripts/e2e/lib/stale-plugin-control-<arm>.patch`, a diff of the
# daemon alone, which leaves the patch it writes out of itself).
#
# Each arm's run reads the driver's checks.txt (main/checks.txt in the arm's evidence directory),
# each line `check <name>: pass|fail|void <detail>`, against the order the driver runs its checks
# in, which this script reads from TestStalePluginBackgroundLive's r.step calls
# (packages/daemon/internal/daemon/stale_plugin_background_live_test.go) and keeps no copy of. An
# arm bites when every check before its own printed pass, in that order, and its own printed fail
# as the last line. limit-child-alive also needs limit-interrupted-work.jsonl beside checks.txt,
# proving the original child L0 ended without its marker before teardown, not just a generation
# move. Each arm prints `arm <arm>: bites at <check> in <n>s: <detail>`, or `arm <arm>: no control
# in <n>s: <why>` or `arm <arm>: void in <n>s: <line>`, and every arm runs whatever the others gave.
#
# Run it from a checkout on a Linux host with what stale-plugin-background.sh needs (its header
# names each tool), as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/stale-plugin-background-limit-controls.sh [--old-commit <rev>] [--arm <arm>]...
# It fetches HEAD and main with no blobs, then uses the main script's shared baseline selector, or,
# with --old-commit <rev>, exactly that old side, refused as the main script's --old-commit is.
# Each --arm <arm> names one arm of the list above to run, and the run makes only the arms named,
# in the list's order, so the arms can run at once as separate runs; with no --arm it makes every
# arm. An --arm that names no arm of the list, or one named twice, is refused with exit 2 before
# anything runs. The inputs check checks every arm's control patch, whichever arms run.
# Before the first arm it takes the selected pre-repair tree into this run's own directory once
# and builds the driver once, with HEAD's stamp, and hands both to every arm's run:
# `--old-commit <baseline> --old-tree <dir>` and STALE_PLUGIN_BACKGROUND_DRIVER. So the old side is
# built and packed in that one tree, at one path, and every arm after the first finds Go's build
# cache and node_modules there; only each arm's fixed side is built afresh.
# STALE_PLUGIN_BACKGROUND_LIMIT_CONTROLS_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept
# and printed) keeps this run's transcript (stale-plugin-background-limit-controls.log) and one
# directory for each arm it makes, which the arm's run is given as
# STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR and which this script empties first: the main script's own
# evidence there, and output.log, all the main script printed. The old tree and the driver are made
# in this run's own directory under TMPDIR, which is removed on any exit.
#
# Exit 0: every arm the run made bit. Exit 2: an input refused, here or by the main script, which
# ends the run at that arm; or no arm that did not bite but one or more void. Exit 1: every other
# failure, an arm that is no control among them. The last line is `stale plugin background limit
# controls e2e: PASS|FAIL … (evidence: <dir>)`.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
old_commit=''
arm_names=()
while [ $# -gt 0 ]; do
  case "$1" in
    --old-commit | --arm)
      [ $# -ge 2 ] && [ -n "$2" ] || {
        echo "FAIL setup: $1 takes a value" >&2
        exit 2
      }
      if [ "$1" = --old-commit ]; then old_commit=$2; else arm_names+=("$2"); fi
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --old-commit and --arm alone" >&2
      exit 2
      ;;
  esac
done

# The arms, in the order they run, each `<arm>:<the check its run must fail at>`.
arms=(
  m-limit-silent:limit-told
  m-limit-kill:limit-child-alive
  m-limit-repeat:limit-told-once
)

# select_arms NAME... sets run_arms to the rows of arms that the names name, in the order of arms,
# or to every row where no name is given. It returns 2 with arm_refusal set for a name that names
# no arm or one given twice.
select_arms() {
  local name row seen=' '
  run_arms=()
  for name in "$@"; do
    [[ "$seen" != *" $name "* ]] || {
      arm_refusal="--arm $name is named twice"
      return 2
    }
    seen+="$name "
    for row in "${arms[@]}"; do
      [ "${row%%:*}" != "$name" ] || continue 2
    done
    arm_refusal="--arm $name names no arm of this script, whose arms are ${arms[*]%%:*}"
    return 2
  done
  for row in "${arms[@]}"; do
    [ "$#" -eq 0 ] || [[ "$seen" == *" ${row%%:*} "* ]] || continue
    run_arms+=("$row")
  done
}
select_arms "${arm_names[@]}" || {
  echo "FAIL setup: $arm_refusal" >&2
  exit 2
}
proof=$root/scripts/e2e/stale-plugin-background.sh
driver_file=packages/daemon/internal/daemon/stale_plugin_background_live_test.go

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-control-patch.sh
. "$root/scripts/e2e/lib/stale-plugin-control-patch.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-baseline.sh
. "$root/scripts/e2e/lib/stale-plugin-baseline.sh"

evidence_dir=${STALE_PLUGIN_BACKGROUND_LIMIT_CONTROLS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-limit-controls-evidence.XXXXXXXX")}
mkdir -p "$evidence_dir"
evidence_dir=$(realpath -e -- "$evidence_dir")
setup_dir=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-limit-controls.XXXXXXXX")
controls_started=$SECONDS
outcomes=()

# finish is the EXIT trap: it removes the run's own directory and prints the last line through
# lib/run-verdict.sh's run_verdict, PASS only for a run that reached its end (run_end) with status
# 0, then waits until the transcript's tee has written that line (transcript_close) and exits with
# run_verdict's status, 2 kept for a refusal or a void arm.
finish() {
  local status=$? verdict_status=0
  rm -rf "$setup_dir"
  (run_verdict "$status" \
    "stale plugin background limit controls e2e: PASS (${outcomes[*]}) in $((SECONDS - controls_started))s (evidence: $evidence_dir)" \
    "stale plugin background limit controls e2e: FAIL at $check (${outcomes[*]:-no arm run}) after $((SECONDS - controls_started))s (evidence: $evidence_dir)") ||
    verdict_status=$?
  transcript_close
  exit "$verdict_status"
}
transcript_to "$evidence_dir/stale-plugin-background-limit-controls.log"
trap finish EXIT

begin inputs
[ -n "${LEGION_OMP_PATH:-}" ] || refuse "LEGION_OMP_PATH is required: stale-plugin-background.sh runs every pane on it"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] || refuse "LEGION_TEST_PG_DSN is required: stale-plugin-background.sh runs each daemon on it"
for tool in go git tar awk jq; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
# The order the driver runs its main run's checks in: the r.step calls of
# TestStalePluginBackgroundLive's body.
mapfile -t order < <(awk '
  /^func TestStalePluginBackgroundLive\(/ { body = 1; next }
  body && /^}/ { exit }
  body && match($0, /r\.step\("[a-z0-9-]+"/) { print substr($0, RSTART + 8, RLENGTH - 9) }
' "$root/$driver_file")
[ "${#order[@]}" -gt 0 ] || fail "$driver_file's TestStalePluginBackgroundLive names no check in an r.step(\"<name>\", …) call"
note "the driver's checks: ${order[*]}"
note "the arms this run makes: ${run_arms[*]%%:*}"
# An index of HEAD's tree of this run's own, which each control patch is checked against, so the
# checkout's own index and working tree are neither read nor written.
GIT_INDEX_FILE=$setup_dir/head.index git -C "$root" read-tree HEAD || fail "could not read HEAD's tree into $setup_dir/head.index"
for row in "${arms[@]}"; do
  arm=${row%%:*} want=${row#*:}
  [[ " ${order[*]} " == *" $want "* ]] || fail "the arm $arm must fail at $want, a check the driver does not run"
  patch=$root/scripts/e2e/lib/stale-plugin-control-$arm.patch
  [ -f "$patch" ] || fail "the arm $arm has no control patch $patch"
  paths=$(control_patch_paths "$patch") || refuse "the control patch $patch $paths"
  applied=$(GIT_INDEX_FILE=$setup_dir/head.index git -C "$root" apply --cached --check "$patch" 2>&1) ||
    refuse "the control patch $patch does not apply cleanly to the tree of HEAD: $applied"
  note "$arm: $(paste -sd ' ' <<<"$paths")"
done
pass

begin history
# Selection and both stamps precede every build, using the same rule as the main script.
fetch_head_and_main || fail "fetching the history of HEAD and of main with no blobs failed; baseline selection and stamps read both"
if [ -n "$old_commit" ]; then
  stale_plugin_baseline "$root" "$old_commit" || refuse "the explicit old side was refused, or a contract stamp could not be read; see the baseline diagnostic above"
else
  stale_plugin_baseline "$root" || refuse "no suitable default old side or contract stamps; see the baseline diagnostic above"
fi
base_sha=$old_sha
note "old side $base_sha; HEAD $head_sha; old stamp $old_stamp; HEAD stamp $stamp"
pass

begin shared
# The old side and the driver every arm takes: the selected pre-repair tree, which the first
# arm builds and packs in place and every later one finds built (Go's build cache and
# node_modules at one path), and the driver, built with HEAD's already validated stamp.
mkdir -p "$setup_dir/old"
git -C "$root" archive "$base_sha" | tar -x -C "$setup_dir/old" || fail "could not take the tree of $base_sha into $setup_dir/old"
build_daemon_driver "$setup_dir/driver.test" "$stamp" || fail "the driver did not build"
note "the old side's tree of $base_sha in $setup_dir/old; the driver $setup_dir/driver.test, built with the stamp $stamp"
pass

# valid_limit_witness FILE accepts exactly one record of L's replacement ending its original child
# L0 before L0's marker.
valid_limit_witness() {
  local witness=$1
  [ -f "$witness" ] && jq -e -s '
    def positive_integer: type == "number" and . > 0 and floor == .;
    length == 1 and (.[0] |
      type == "object" and
      .check == "limit-child-alive" and .child == "L0" and
      (.pid | positive_integer) and (.startTicks | positive_integer) and
      (.fromGeneration | positive_integer) and
      (.toGeneration | type == "number" and floor == .) and
      .toGeneration > .fromGeneration and
      (.observedAt | type == "string" and length > 0) and
      .childEnded == true and .markerAbsent == true)
  ' "$witness" >/dev/null 2>&1
}

# limit_tellings FILE WORKER prints how many tellings of WORKER's hold the driver's tellings.jsonl
# FILE records, 0 where the driver read none and wrote no file; it fails on a file it cannot read.
limit_tellings() {
  local file=$1 worker=$2
  if [ ! -e "$file" ]; then
    echo 0
    return
  fi
  jq -e -s --arg worker "$worker" '[.[] | select(type == "object" and .worker == $worker)] | length' "$file" 2>/dev/null
}

# judge_arm WANT STATUS CHECKS sets outcome (bites, void, refused or none) and arm_why for one arm's
# run, which exited with STATUS and whose driver wrote CHECKS: it bites when CHECKS holds a pass
# line for each check the driver runs before WANT, in the driver's order, and then WANT's fail line,
# as its last. Each arm also needs the evidence of its own failure in the same evidence directory,
# so a harness failure at its check is no bite: limit-child-alive the driver's complete limit
# witness, limit-told no telling of L in tellings.jsonl, and limit-told-once two or more.
# arm_why, and no common name such as why: lib/start-settings.test.ts reads every e2e script as
# one namespace, so the checks.txt captures written into a common name would reach every other
# script's variable of that name.
judge_arm() {
  local want=$1 status=$2 checks=$3 at=0 line name verdict detail witness told
  outcome=none arm_why=''
  if [ "$status" -eq 0 ]; then
    arm_why="the run passed every check"
    return
  fi
  if [ ! -s "$checks" ]; then
    outcome=$([ "$status" -eq 2 ] && echo refused || echo none)
    arm_why="the run ended with status $status before its first check"
    return
  fi
  while IFS= read -r line; do
    [[ "$line" =~ ^check\ ([a-z0-9-]+):\ (pass|fail|void)(\ (.*))?$ ]] || {
      arm_why="$checks holds a line that is no check's: $line"
      return
    }
    name=${BASH_REMATCH[1]} verdict=${BASH_REMATCH[2]} detail=${BASH_REMATCH[4]}
    if [ "$name" != "${order[$at]:-}" ]; then
      arm_why="its line $((at + 1)) names $name, where the driver's check $((at + 1)) is ${order[$at]:-none}"
      return
    fi
    at=$((at + 1))
    case "$verdict" in
      void)
        outcome=void arm_why=$line
        return
        ;;
      fail)
        if [ "$name" = "$want" ] && [ "$at" -eq "$(wc -l <"$checks")" ]; then
          case "$want" in
            limit-child-alive)
              witness=${checks%/*}/limit-interrupted-work.jsonl
              if ! valid_limit_witness "$witness"; then
                arm_why="$want failed without one valid witness of L0's interrupted work in $witness"
                return
              fi
              ;;
            limit-told | limit-told-once)
              if ! told=$(limit_tellings "${checks%/*}/tellings.jsonl" L); then
                arm_why="$want failed, and ${checks%/*}/tellings.jsonl cannot be read"
                return
              fi
              if [ "$want" = limit-told ] && [ "$told" -ne 0 ]; then
                arm_why="$want failed, but tellings.jsonl records $told telling(s) of L: the failure is not a missing telling"
                return
              fi
              if [ "$want" = limit-told-once ] && [ "$told" -lt 2 ]; then
                arm_why="$want failed, but tellings.jsonl records $told telling(s) of L: the failure is not a repeated telling"
                return
              fi
              ;;
          esac
          outcome=bites arm_why=$detail
        elif [ "$name" = "$want" ]; then
          arm_why="$want failed, and the run printed further checks after it"
        else
          arm_why="the run failed at $name, not at $want: $detail"
        fi
        return
        ;;
      pass)
        if [ "$name" = "$want" ]; then
          arm_why="$want passed: $detail"
          return
        fi
        ;;
    esac
  done <"$checks"
  arm_why="the run stopped with status $status after ${order[$((at - 1))]}, before $want"
}

# run_arm ARM WANT makes the main run for one arm, with its control patch, and records its outcome.
run_arm() {
  local arm=$1 want=$2 dir=$evidence_dir/$1 patch status started=$SECONDS refusal
  patch=$root/scripts/e2e/lib/stale-plugin-control-$arm.patch
  rm -rf "$dir"
  mkdir -p "$dir"
  note "bash scripts/e2e/stale-plugin-background.sh --part main --old-commit $base_sha --old-tree $setup_dir/old --control-patch $patch; output in $dir/output.log"
  set +e
  STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR=$dir STALE_PLUGIN_BACKGROUND_DRIVER=$setup_dir/driver.test \
    bash "$proof" --part main --old-commit "$base_sha" --old-tree "$setup_dir/old" --control-patch "$patch" >"$dir/output.log" 2>&1
  status=$?
  set -e
  judge_arm "$want" "$status" "$dir/main/checks.txt"
  case "$outcome" in
    bites)
      echo "arm $arm: bites at $want in $((SECONDS - started))s: $arm_why"
      outcomes+=("$arm bites")
      ;;
    void)
      echo "arm $arm: void in $((SECONDS - started))s: $arm_why"
      outcomes+=("$arm void")
      ;;
    refused)
      refusal=$(grep -m1 '^FAIL ' "$dir/output.log" || true)
      refuse "stale-plugin-background.sh refused the arm $arm's run (exit 2): ${refusal:-see $dir/output.log}"
      ;;
    *)
      echo "arm $arm: no control in $((SECONDS - started))s: $arm_why (see $dir/output.log)"
      outcomes+=("$arm no-control")
      ;;
  esac
}

for row in "${run_arms[@]}"; do
  begin "arm-${row%%:*}"
  note "must fail at ${row#*:}, every check before it passing"
  run_arm "${row%%:*}" "${row#*:}"
done

check=verdict
case " ${outcomes[*]} " in
  *" no-control "*) exit 1 ;;
  *" void "*) exit 2 ;;
esac
run_end
