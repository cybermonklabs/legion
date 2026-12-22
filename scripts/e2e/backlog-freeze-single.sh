#!/usr/bin/env bash
# The single-node proof of the backlog freeze (v-backlog-freeze of INFRA-3570's Verification): after
# a person moves an issue to backlog through the real `dispatch` CLI, no line with a time more than
# 10 seconds after the move is in either writer's file, the issue's sessions end, the store holds
# no save of its work, its admission slot returns once its sessions ended, and the task's pull
# request stays in the merge queue at its place. scripts/e2e/docs/backlog-freeze-single.md says
# what each run drives and reads, and what stands in.
#
#   . STATE/env.sh     # from scripts/e2e/single-node-env.sh up STATE
#   bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> [--label LABEL] [--control | --positive]
#
# It runs the driver (TestBacklogFreezeSingleNode, packages/daemon/internal/daemon/
# backlog_freeze_single_live_test.go, -tags e2e) on the daemon's rig through lib/live-rig.sh's
# live_rig_proof, once on each of two trees, each a candidate tree with this checkout's three driver
# files laid over it:
#   control   the candidate with the freeze taken out (testdata/backlog-freeze-kind-no-freeze.patch):
#             its verdict line must say background-writer=FAIL, and a verdict of INCONCLUSIVE is no
#             valid control
#   positive  the candidate itself: its verdict line must say verdict=PASS
# The control runs first. --control or --positive runs that one alone. Each run's daemon runs the
# production tmux runtime on a private tmux server of its own, under SINGLE_NODE_TMUX_TMPDIR.
#
# The candidate is <rev>, a commit of this checkout's git: its tree, taken with `git archive`, with
# packages/daemon/internal/daemon/backlog_freeze_{single,kind}_live_test.go and
# backlog_freeze_judge_test.go of this checkout laid over it, so a candidate from before the driver
# runs the same check; a candidate whose test helpers the driver no longer compiles against fails at
# its run's `driver` check.
#
# The last lines it prints are each run's verdict line (BACKLOG-FREEZE-VERDICT run=<label>-<run>
# ...), then `backlog freeze single-node e2e (<runs>): PASS|FAIL ...`. It exits 0 when the control
# fails at the background writer and the positive passes, 1 otherwise, 2 on a refused input. The
# evidence is SINGLE_NODE_STATE/evidence/<label>/: a directory of each run's name (a live_rig_proof
# evidence directory with the driver's backlog-freeze-verdict.txt, -verdict.json, -readings.json,
# the daemon's log, the panes, the model's requests and the queue's), each tree's patch and bun
# logs, and run-info.txt.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

check=arguments
note() { printf '  %s\n' "$*"; }
fail() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 1
}
refuse() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 2
}
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

candidate=''
label=''
runs=(control positive)
while [ "$#" -gt 0 ]; do
  case "$1" in
    --candidate)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "--candidate takes the commit the candidate daemon is built from"
      candidate=$2
      shift 2
      ;;
    --label)
      [ "$#" -ge 2 ] && [[ $2 =~ ^[a-z0-9][a-z0-9-]*$ ]] || refuse "--label takes a run label of lower-case letters, digits and dashes"
      label=$2
      shift 2
      ;;
    --control) runs=(control); shift ;;
    --positive) runs=(positive); shift ;;
    *) refuse "unknown argument '$1': this script takes --candidate <rev>, --label LABEL, and --control or --positive" ;;
  esac
done
[ -n "$candidate" ] || refuse "--candidate <rev> is required: the commit the candidate daemon is built from"
[ -n "${SINGLE_NODE_STATE:-}" ] && [ -d "$SINGLE_NODE_STATE" ] ||
  refuse "SINGLE_NODE_STATE is unset: run scripts/e2e/single-node-env.sh up STATE and source STATE/env.sh first"
[ -n "${SINGLE_NODE_TMUX_TMPDIR:-}" ] || refuse "SINGLE_NODE_TMUX_TMPDIR is unset: source the environment's env.sh"
label=${label:-bfreeze-single-$(date -u +%Y%m%dT%H%M%SZ)}

started=$SECONDS
title="backlog freeze single-node e2e (${runs[*]})"
driver_files=(
  packages/daemon/internal/daemon/backlog_freeze_single_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_kind_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_judge_test.go
)
control_patch=$root/scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch
evidence=$SINGLE_NODE_STATE/evidence/$label
work=$SINGLE_NODE_STATE/runs/$label
lines=()

finish() {
  local status=$?
  local line
  for line in "${lines[@]}"; do
    printf '%s\n' "$line"
  done
  if [ -n "$work" ] && [ -d "$work" ]; then
    rm -rf "$work" || { echo "could not remove the run's trees $work" >&2; status=1; }
  fi
  run_verdict "$status" \
    "$title: PASS in $((SECONDS - started))s (label $label, evidence: $evidence)" \
    "$title: FAIL at $check after $((SECONDS - started))s (label $label, evidence: $evidence)"
}
trap finish EXIT

check=prerequisites
for tool in git tar bun patch go; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
for name in LEGION_TEST_PG_DSN LEGION_OMP_PATH LEGION_TMUX_PATH; do
  [ -n "${!name:-}" ] || refuse "$name is unset: source the environment's env.sh (scripts/e2e/single-node-env.sh)"
done
sha=$(git -C "$root" rev-parse --verify "$candidate^{commit}" 2>/dev/null) ||
  refuse "--candidate '$candidate' names no commit of this checkout"
[ ! -e "$evidence" ] || refuse "the label $label has evidence already at $evidence; take another --label"
mkdir -p "$evidence" "$work"
harness=$(git -C "$root" rev-parse HEAD)
{
  printf 'label: %s\n' "$label"
  printf 'candidate: %s (%s)\n' "$sha" "$candidate"
  printf 'harness: %s (this checkout, whose driver files are laid over each tree)\n' "$harness"
  git -C "$root" status --short -- "${driver_files[@]}" "$control_patch" scripts/e2e/backlog-freeze-single.sh scripts/e2e/single-node-env.sh |
    sed 's/^/harness change not committed: /'
  printf 'started: %s\n' "$(date -u +%FT%TZ)"
  printf 'runs: %s\n' "${runs[*]}"
} >"$evidence/run-info.txt"
note "label $label: the candidate $sha ($candidate), runs ${runs[*]}, evidence $evidence"

# make_tree NAME [PATCH]: the candidate's tree in $work/NAME, this checkout's driver files laid over
# it, PATCH applied (patch --fuzz=0), and node_modules of its own, which the driver packs the
# plugins and runs the dispatch CLI through.
make_tree() {
  local tree=$work/$1 file
  mkdir -p "$tree"
  git -C "$root" archive "$sha" | tar -x -C "$tree" || fail "could not take the tree of $sha"
  for file in "${driver_files[@]}"; do
    mkdir -p "$(dirname "$tree/$file")"
    cp "$root/$file" "$tree/$file" || fail "could not lay $file over the tree of $sha"
  done
  if [ -n "${2:-}" ]; then
    (cd "$tree" && patch --batch --forward --fuzz=0 -p1 <"$2") >"$evidence/$1-patch.log" 2>&1 ||
      fail "the control patch $(basename "$2") does not apply to the tree of $sha; see $evidence/$1-patch.log"
  fi
  (cd "$tree" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/$1-bun-install.log" 2>&1 ||
    fail "bun install in the $1 tree failed; see $evidence/$1-bun-install.log"
  note "the $1 tree: $sha${2:+ with $(basename "$2")}, this checkout's driver laid over it"
}

check=trees
for run in "${runs[@]}"; do
  if [ "$run" = control ]; then
    make_tree control "$control_patch"
  else
    make_tree positive
  fi
done

# run_driver RUN EXPECT: one run of the driver over RUN's tree, into RUN's evidence; EXPECT is
# live_rig_proof's (pass, or fail, which holds only that the test ran).
run_driver() {
  local run=$1 expect=$2 tree=$work/$1 out=$evidence/$1 tmuxdir=$SINGLE_NODE_TMUX_TMPDIR/$label-$1
  mkdir -p "$out" "$tmuxdir"
  (
    cd "$tree"
    export LEGION_E2E_REPO_ROOT="$tree" BACKLOG_FREEZE_RUN="$label-$run" BACKLOG_FREEZE_TMUX_TMPDIR="$tmuxdir"
    bash -c 'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "$2" "$3" "^TestBacklogFreezeSingleNode\$" "$4" "$5" standin' \
      backlog-freeze-single "$tree" "backlog freeze single-node $run" "backlog-freeze-single-$run" "$out" "$expect"
  )
}

# verdict_of RUN: the driver's verdict line of RUN, or nothing where it wrote none.
verdict_of() {
  local file=$evidence/$1/backlog-freeze-verdict.txt
  [ -s "$file" ] || return 0
  head -n 1 "$file"
}

for run in "${runs[@]}"; do
  check=$run
  if [ "$run" = control ]; then
    run_driver control fail || fail "the control run did not run its test; see $evidence/control"
    line=$(verdict_of control)
    [ -n "$line" ] || fail "the control run wrote no verdict line: its driver ended before its reads; see $evidence/control/proof.log"
    lines+=("$line")
    note "$line"
    case " $line " in
      *" verdict=INCONCLUSIVE "*) fail "the control's verdict is INCONCLUSIVE: its pull request left its queue entry by the read, so it is no valid control: $line" ;;
      *" background-writer=FAIL "*) note "the control fails at the background writer, as the check says it must" ;;
      *) fail "the control's verdict does not fail at the background writer, so this run cannot show the freeze: $line" ;;
    esac
  else
    run_driver positive pass || fail "the positive run failed; its verdict: $(verdict_of positive); see $evidence/positive"
    line=$(verdict_of positive)
    lines+=("$line")
    note "$line"
    case " $line " in
      *" verdict=PASS "*) ;;
      *) fail "the positive run passed its driver but its verdict line does not say PASS: ${line:-none}" ;;
    esac
  fi
done
printf 'finished: %s\n' "$(date -u +%FT%TZ)" >>"$evidence/run-info.txt"
run_end
