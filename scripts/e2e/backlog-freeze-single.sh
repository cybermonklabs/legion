#!/usr/bin/env bash
# The single-node proof of the backlog freeze, v-backlog-freeze of INFRA-3570's Verification as
# its v115 words it: after a person moves an issue to backlog through the real `dispatch` CLI, no
# line with a time more than 10 seconds after the move is in either writer's file, the issue's
# sessions end, the store holds nothing new for the issue (Legion makes no save at the move), and
# the task's pull request stays in the merge queue at its place. scripts/e2e/docs/
# backlog-freeze-single.md says what each run drives and reads, and what stands in.
#
#   . STATE/env.sh     # from scripts/e2e/single-node-env.sh up STATE
#   bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> [--label LABEL] [--control | --positive]
#     [--model gateway|standin] [--queue github|standin]
#
# It runs the driver (TestBacklogFreezeSingleNode, packages/daemon/internal/daemon/
# backlog_freeze_single_live_test.go, -tags e2e) on the daemon's rig through lib/live-rig.sh's
# live_rig_proof, once on each of two trees, each a candidate tree with this checkout's harness
# files laid over it:
#   control   the candidate with the freeze taken out (testdata/backlog-freeze-kind-no-freeze.patch):
#             its verdict line must say background-writer=FAIL, and a verdict of INCONCLUSIVE is no
#             valid control
#   positive  the candidate itself: its verdict line must say verdict=PASS
# The control runs first. --control or --positive runs that one alone; two calls with one --label
# write one evidence directory, each run's beside the other's. Each run's daemon runs the
# production tmux runtime on a private tmux server of its own, under SINGLE_NODE_TMUX_TMPDIR, and
# reaches the NATS and the listener of the compose file that single-node-env.sh runs, where its
# env.sh names them (LEGION_E2E_RIG_NATS_URL and the three beside it).
#
# --model is the agents' model: gateway, the default and the check of record's (real agents, with
# LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE and LEGION_E2E_MODEL_BASE_URL set), or
# standin, the driver's scripted stand-in, for a debug run. --queue is the merge queue: github, the
# default and the check of record's, the test repository's own (BACKLOG_FREEZE_GITHUB_REPO,
# BACKLOG_FREEZE_GITHUB_TOKEN_FILE and BACKLOG_FREEZE_GITHUB_RULESET, which the caller gives and no
# file of this repository names), or standin, the GraphQL stand-in, for a debug run. The verdict
# line names both (model=, queue=).
#
# The candidate is <rev>, a commit of this checkout's git: its tree, taken with `git archive`, with
# this checkout's harness files (harness_files below) laid over it, so a candidate from before the
# driver runs the same check; a candidate whose test helpers the driver no longer compiles against
# fails at its run's `driver` check.
#
# The last lines it prints are each run's verdict line (BACKLOG-FREEZE-VERDICT
# check=v-backlog-freeze@v115 run=<label>-<run> ...), then `backlog freeze single-node e2e (<runs>):
# PASS|FAIL ...`. It exits 0 when the control fails at the background writer and the positive
# passes, 1 otherwise, 2 on a refused input. The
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
model=gateway
queue=github
runs=(control positive)
while [ "$#" -gt 0 ]; do
  case "$1" in
    --candidate)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "--candidate takes the commit the candidate daemon is built from"
      candidate=$2
      shift 2
      ;;
    --label)
      [ "$#" -ge 2 ] && [[ $2 =~ ^[A-Za-z0-9][A-Za-z0-9-]*$ ]] || refuse "--label takes a run label of letters, digits and dashes"
      label=$2
      shift 2
      ;;
    --model)
      [ "$#" -ge 2 ] && [[ $2 == gateway || $2 == standin ]] || refuse "--model takes gateway or standin"
      model=$2
      shift 2
      ;;
    --queue)
      [ "$#" -ge 2 ] && [[ $2 == github || $2 == standin ]] || refuse "--queue takes github or standin"
      queue=$2
      shift 2
      ;;
    --control) runs=(control); shift ;;
    --positive) runs=(positive); shift ;;
    *) refuse "unknown argument '$1': this script takes --candidate <rev>, --label LABEL, --model, --queue, and --control or --positive" ;;
  esac
done
if [ "$queue" = github ]; then
  for name in BACKLOG_FREEZE_GITHUB_REPO BACKLOG_FREEZE_GITHUB_TOKEN_FILE BACKLOG_FREEZE_GITHUB_RULESET; do
    [ -n "${!name:-}" ] || refuse "--queue github takes $name; --queue standin runs a debug run on the stand-in"
  done
  [ -r "$BACKLOG_FREEZE_GITHUB_TOKEN_FILE" ] || refuse "BACKLOG_FREEZE_GITHUB_TOKEN_FILE names no file this run can read"
else
  unset BACKLOG_FREEZE_GITHUB_REPO BACKLOG_FREEZE_GITHUB_TOKEN_FILE BACKLOG_FREEZE_GITHUB_RULESET
fi
[ -n "$candidate" ] || refuse "--candidate <rev> is required: the commit the candidate daemon is built from"
[ -n "${SINGLE_NODE_STATE:-}" ] && [ -d "$SINGLE_NODE_STATE" ] ||
  refuse "SINGLE_NODE_STATE is unset: run scripts/e2e/single-node-env.sh up STATE and source STATE/env.sh first"
[ -n "${SINGLE_NODE_TMUX_TMPDIR:-}" ] || refuse "SINGLE_NODE_TMUX_TMPDIR is unset: source the environment's env.sh"
label=${label:-bfreeze-single-$(date -u +%Y%m%dT%H%M%SZ)}

started=$SECONDS
title="backlog freeze single-node e2e (${runs[*]})"
harness_files=(
  packages/daemon/internal/daemon/backlog_freeze_single_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_single_modes_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_kind_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_judge_test.go
  packages/daemon/internal/daemon/rig_live_test.go
  packages/daemon/internal/daemon/rig_nats_live_test.go
  scripts/e2e/lib/live-rig.sh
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
for run in "${runs[@]}"; do
  [ ! -e "$evidence/$run" ] || refuse "the label $label has a $run run already at $evidence/$run; take another --label"
done
mkdir -p "$evidence" "$work"
harness=$(git -C "$root" rev-parse HEAD)
{
  printf 'label: %s\n' "$label"
  printf 'candidate: %s (%s)\n' "$sha" "$candidate"
  printf 'harness: %s (this checkout, whose driver files are laid over each tree)\n' "$harness"
  git -C "$root" status --short -- "${harness_files[@]}" "$control_patch" scripts/e2e/backlog-freeze-single.sh scripts/e2e/single-node-env.sh |
    sed 's/^/harness change not committed: /'
  printf 'started: %s\n' "$(date -u +%FT%TZ)"
  printf 'runs: %s\n' "${runs[*]}"
  printf 'model: %s; queue: %s\n' "$model" "$queue"
  printf 'check: v-backlog-freeze at Verification v115 of INFRA-3570 (the verdict judges its clauses: in-turn-writer, background-writer, sessions-end, no-save, queue-place)\n'
  printf 'built from the candidate tree (control: with %s applied): the daemon, the scratch Dispatch (./cmd/dispatch), the dispatch CLI the person runs, the panes'"'"' plugins and worker shim\n' "$(basename "$control_patch")"
  if [ -n "${LEGION_E2E_RIG_NATS_URL:-}" ] && [ -s "$SINGLE_NODE_STATE/compose/images.txt" ]; then
    printf 'NATS and the Envoy listener: the compose file single-node-env.sh runs, as %s says:\n' "$SINGLE_NODE_STATE/compose/images.txt"
    sed 's/^/  /' "$SINGLE_NODE_STATE/compose/images.txt"
  else
    printf "NATS and the Envoy listener: the rig's own, at the commit each run's listener.txt names\n"
  fi
  printf 'Oh My Pi: %s\n' "$("$LEGION_OMP_PATH" --version 2>/dev/null | head -n 1)"
  printf 'tmux: %s\n' "$("$LEGION_TMUX_PATH" -V 2>/dev/null)"
  printf 'PostgreSQL: the CI image scripts/e2e/single-node-env.sh pins\n'
} >>"$evidence/run-info.txt"
note "label $label: the candidate $sha ($candidate), runs ${runs[*]}, evidence $evidence"

# make_tree NAME [PATCH]: the candidate's tree in $work/NAME, this checkout's driver files laid over
# it, PATCH applied (patch --fuzz=0), and node_modules of its own, which the driver packs the
# plugins and runs the dispatch CLI through.
make_tree() {
  local tree=$work/$1 file
  mkdir -p "$tree"
  git -C "$root" archive "$sha" | tar -x -C "$tree" || fail "could not take the tree of $sha"
  for file in "${harness_files[@]}"; do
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
    bash -c 'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "$2" "$3" "^TestBacklogFreezeSingleNode\$" "$4" "$5" "$6"' \
      backlog-freeze-single "$tree" "backlog freeze single-node $run" "backlog-freeze-single-$run" "$out" "$expect" "$model"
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
