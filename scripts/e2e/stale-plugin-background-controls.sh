#!/usr/bin/env bash
# The negative controls of scripts/e2e/stale-plugin-background.sh, the live proof that an automatic
# plugin-contract refresh waits for the background work a worker's process reported: its main run
# (`--part main`), made once for each arm below that the run makes, over a fixed side that lacks one
# part of the fix, must fail at the check that part holds, and at no check before it. Such an arm
# bites. A run that passes, that fails at another check, whose race is void, or that ends before its
# first check is no control. scripts/e2e/docs/stale-plugin-background-controls.md says why each arm
# fails where it does.
#
# The arms, in the order they run, and the check each must fail at:
#   unfixed       boot-hold            the pre-repair baseline at HEAD's contract: no part of the fix
#   m-sweep       boot-hold            the stale-plugin lane's decision reads no hold
#   m-register    host-register        a stale re-registration reads no hold
#   m-wake        race-child-alive     a parked wake's recheck reads no activity
#   m-final       race-child-alive     nothing overturns a parked replacement at its wake's turn
#   m-resume      paced-take           no refresh is owed after a hold is raised
#   m-controller  controller-relaunch  the project controller is held as a worker is
#   d-activity    host-activity        claims/activity refuses a stale claim again
#   d-bypass      host-grant-refused   no claim is stale to any route
#   d-generation  host-old-generation  claims/activity takes a secret of an earlier launch
# unfixed's fixed side is a tree this script prepares and hands the main script as
# `--fixed-tree <dir>`: a `git archive` of lib/stale-plugin-baseline.sh's pre-repair old side,
# shared with the main script, with only the daemon API contract entries HEAD adds copied from HEAD, each
# packages/daemon/internal/api/contract_<id>_<slug>.go with its fixture
# packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json. So it speaks HEAD's contract
# with the code from before the fix, built with HEAD's stamp as the main script builds it. Every
# other arm's fixed side is HEAD with the arm's one change applied: its control patch,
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
# as the last line. race-child-alive, and unfixed's boot-hold, also need interrupted-work.jsonl
# beside checks.txt, naming that check, proving the original child (R; at the boot, the child of
# the claim the boot relaunched) ended without its marker before teardown, not just a generation
# move. d-generation's fail line must carry H's row read after the old generation's report, at its
# current generation with no running work (row-after-old-report), not the 204 alone.
# Each arm prints `arm <arm>: bites at <check> in <n>s: <detail>`, or `arm <arm>: no control in
# <n>s: <why>` or `arm <arm>: void in <n>s: <line>`, and every arm runs whatever the others gave.
#
# Run it from a checkout on a Linux host with what stale-plugin-background.sh needs (its header
# names each tool), as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/stale-plugin-background-controls.sh [--old-commit <rev>] [--arm <arm>]...
# It fetches HEAD and main with no blobs, then uses the main script's shared baseline selector, or,
# with --old-commit <rev>, exactly that old side, refused as the main script's --old-commit is. A
# head built on a merge train's base names that base: main takes the train's groups as squash
# commits, so such a head's merge base with main predates them, and the unfixed tree would take in
# the groups' contract entries as well as the repair's.
# Each --arm <arm> names one arm of the list above to run, and the run makes only the arms named,
# in the list's order, so the arms can run at once as separate runs; with no --arm it makes every
# arm. An --arm that names no arm of the list, or one named twice, is refused with exit 2 before
# anything runs. The inputs check checks every arm's control patch, whichever arms run.
# Before the first arm it takes the selected pre-repair tree into this run's own directory once
# and builds the driver once, with HEAD's stamp,
# and hands both to every arm's run: `--old-commit <baseline> --old-tree <dir>` and
# STALE_PLUGIN_BACKGROUND_DRIVER. So the old side is built and packed in that one tree, at one path,
# and every arm after the first finds Go's build cache and node_modules there; only each arm's fixed
# side is built afresh. STALE_PLUGIN_BACKGROUND_CONTROLS_EVIDENCE_DIR (default a fresh directory
# under TMPDIR, kept and printed) keeps this run's transcript (stale-plugin-background-controls.log)
# and one directory for each arm it makes, which the arm's run is given as
# STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR and which this script empties first: the main script's own
# evidence there, and output.log, all the main script printed. The old tree, the driver and the
# unfixed tree are made in this run's own directory under TMPDIR; the unfixed tree is removed once
# its arm has run, and the whole directory on any exit.
#
# Exit 0: every arm the run made bit. Exit 2: an input refused, here or by the main script, which
# ends the run at that arm; or no arm that did not bite but one or more void. Exit 1: every other
# failure, an arm that is no control among them. The last line is `stale plugin background controls
# e2e: PASS|FAIL … (evidence: <dir>)`.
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
  unfixed:boot-hold
  m-sweep:boot-hold
  m-register:host-register
  m-wake:race-child-alive
  m-final:race-child-alive
  m-resume:paced-take
  m-controller:controller-relaunch
  d-activity:host-activity
  d-bypass:host-grant-refused
  d-generation:host-old-generation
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
# The paths of a daemon API contract entry and of its fixture, as scripts/daemon-contract-order.sh
# and scripts/daemon-contract.sh read them.
entry_dir=packages/daemon/internal/api
fixture_dir=packages/contracts/fixtures/daemon-api/contracts
entry_name='^contract_([0-9]{14})_([a-z0-9]+(-[a-z0-9]+)*)[.]go$'

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-control-patch.sh
. "$root/scripts/e2e/lib/stale-plugin-control-patch.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-baseline.sh
. "$root/scripts/e2e/lib/stale-plugin-baseline.sh"

evidence_dir=${STALE_PLUGIN_BACKGROUND_CONTROLS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-controls-evidence.XXXXXXXX")}
mkdir -p "$evidence_dir"
evidence_dir=$(realpath -e -- "$evidence_dir")
setup_dir=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-controls.XXXXXXXX")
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
    "stale plugin background controls e2e: PASS (${outcomes[*]}) in $((SECONDS - controls_started))s (evidence: $evidence_dir)" \
    "stale plugin background controls e2e: FAIL at $check (${outcomes[*]:-no arm run}) after $((SECONDS - controls_started))s (evidence: $evidence_dir)") ||
    verdict_status=$?
  transcript_close
  exit "$verdict_status"
}
transcript_to "$evidence_dir/stale-plugin-background-controls.log"
trap finish EXIT

begin inputs
[ -n "${LEGION_OMP_PATH:-}" ] || refuse "LEGION_OMP_PATH is required: stale-plugin-background.sh runs every pane on it"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] || refuse "LEGION_TEST_PG_DSN is required: stale-plugin-background.sh runs each daemon on it"
for tool in go git tar awk; do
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
  [ "$arm" != unfixed ] || continue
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
# Read Git's status here, not in a process substitution whose failure the loop would miss.
entry_changes=$(git -C "$root" diff --name-only --diff-filter=A "$base_sha" HEAD -- "$entry_dir") || fail "could not read the contract entries HEAD adds"
entries=()
while IFS= read -r path; do
  [[ "${path##*/}" =~ $entry_name ]] || continue
  fixture=${path##*/contract_}
  fixture=$fixture_dir/${fixture%.go}.json
  git -C "$root" cat-file -e "HEAD:$fixture" 2>/dev/null || fail "HEAD's contract entry $path has no fixture $fixture"
  entries+=("$path" "$fixture")
done <<<"$entry_changes"
[ "${#entries[@]}" -gt 0 ] || fail "HEAD adds no contract entry under $entry_dir over $base_sha, so the baseline tree cannot be raised to HEAD's contract"
note "baseline $base_sha; HEAD $head_sha adds ${entries[*]}"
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

# prepare_unfixed DIR makes the unfixed arm's fixed side in DIR: the selected pre-repair tree
# with the contract entries HEAD adds, and their fixtures, taken from HEAD.
prepare_unfixed() {
  mkdir -p "$1"
  git -C "$root" archive "$base_sha" | tar -x -C "$1" || fail "could not take the tree of $base_sha into $1"
  git -C "$root" archive HEAD -- "${entries[@]}" | tar -x -C "$1" || fail "could not take ${entries[*]} of HEAD into $1"
  note "unfixed: the tree of $base_sha with ${entries[*]} of HEAD $head_sha, in $1"
}

# valid_interruption_witness FILE CHECK [CHILD] accepts exactly one original-child interruption
# record of the check CHECK: of the child CHILD where one is given, else of any child it names.
valid_interruption_witness() {
  local interruption=$1 check=$2 child=${3:-}
  [ -f "$interruption" ] && jq -e -s --arg check "$check" --arg child "$child" '
    def positive_integer: type == "number" and . > 0 and floor == .;
    length == 1 and (.[0] |
      type == "object" and
      .check == $check and
      (.child | type == "string" and length > 0) and
      ($child == "" or .child == $child) and
      (.pid | positive_integer) and (.startTicks | positive_integer) and
      (.fromGeneration | positive_integer) and
      (.toGeneration | type == "number" and floor == .) and
      .toGeneration > .fromGeneration and
      (.observedAt | type == "string" and length > 0) and
      .childEnded == true and .markerAbsent == true)
  ' "$interruption" >/dev/null 2>&1
}

# judge_arm ARM WANT STATUS CHECKS sets outcome (bites, void, refused or none) and arm_why for the
# arm ARM's run, which exited with STATUS and whose driver wrote CHECKS: it bites when CHECKS holds
# a pass line for each check the driver runs before WANT, in the driver's order, and then WANT's
# fail line, as its last, with what that failure must show beyond its check's name.
# race-child-alive, and unfixed's boot-hold, need the driver's complete interruption witness of that
# check in the same evidence directory: m-sweep's boot-hold needs none, since the claim that takes
# its free credit can be M, which has no child. d-generation's fail line must carry H's row read at
# its current generation with no running work, since the route answers 204 even for a report it
# drops.
# arm_why, and no common name such as why: lib/start-settings.test.ts reads every e2e script as
# one namespace, so the checks.txt captures written into a common name would reach every other
# script's variable of that name.
judge_arm() {
  local arm=$1 want=$2 status=$3 checks=$4 at=0 line name verdict detail interruption current='' read_generation=''
  local cleared='(^| )row-after-old-report answered=[0-9]+ current=([0-9]+) generation=([0-9]+) state=[^ ]+ running=false( |$)'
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
          interruption=${checks%/*}/interrupted-work.jsonl
          case "$arm:$want" in
            *:race-child-alive)
              if ! valid_interruption_witness "$interruption" race-child-alive R; then
                arm_why="$want failed without one valid original-child interruption witness in $interruption"
                return
              fi
              ;;
            unfixed:boot-hold)
              if ! valid_interruption_witness "$interruption" boot-hold; then
                arm_why="$want failed without one valid boot-hold interruption witness in $interruption"
                return
              fi
              ;;
            d-generation:host-old-generation)
              if [[ "$detail" =~ $cleared ]]; then
                current=${BASH_REMATCH[2]} read_generation=${BASH_REMATCH[3]}
              fi
              if [[ -z $current || $current != "$read_generation" ]]; then
                arm_why="$want failed without H's row read at its current generation with no running work: $detail"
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

# run_arm ARM WANT makes the main run for one arm, with its fixed side, and records its outcome.
run_arm() {
  local arm=$1 want=$2 dir=$evidence_dir/$1 side=() status started=$SECONDS refusal
  rm -rf "$dir"
  mkdir -p "$dir"
  if [ "$arm" = unfixed ]; then
    prepare_unfixed "$setup_dir/unfixed"
    side=(--fixed-tree "$setup_dir/unfixed")
  else
    side=(--control-patch "$root/scripts/e2e/lib/stale-plugin-control-$arm.patch")
  fi
  note "bash scripts/e2e/stale-plugin-background.sh --part main --old-commit $base_sha --old-tree $setup_dir/old ${side[*]}; output in $dir/output.log"
  set +e
  STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR=$dir STALE_PLUGIN_BACKGROUND_DRIVER=$setup_dir/driver.test \
    bash "$proof" --part main --old-commit "$base_sha" --old-tree "$setup_dir/old" "${side[@]}" >"$dir/output.log" 2>&1
  status=$?
  set -e
  [ "$arm" != unfixed ] || rm -rf "$setup_dir/unfixed"
  judge_arm "$arm" "$want" "$status" "$dir/main/checks.txt"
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
