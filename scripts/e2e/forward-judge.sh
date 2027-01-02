#!/usr/bin/env bash
set -euo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
mode=${1:---controls}
if [ "$#" -gt 0 ]; then shift; fi
reader=$root/scripts/e2e/lib/forward-judge-evidence.py

review_base() {
  jq -er --slurpfile principals "$1/snapshots/before-review/review-principals.json" \
    --slurpfile workflow "$1/snapshots/before-review/workflow.json" '
    select(.captured and .target.mode == "staging" and (.title | startswith("[staging-run review-wait "))) |
    . as $run | $principals[0] as $proof |
    select($run.issue == $workflow[0].issue
      and $run.target.repo == $proof.repository and $run.target.baseBranch == $proof.base
      and $run.target.review.repositoryId == $proof.repository_id and $run.target.review.rulesetId == $proof.ruleset
      and $run.reviewPull.number == $proof.number and $run.reviewPull.id == $proof.pull_id
      and $run.reviewPull.head == $proof.head
      and any($workflow[0].people.waits[].task_wait; .current
        and .id == $run.reviewPull.waitId and .session == $run.reviewPull.mergerSession)) |
    .target.baseBranch | strings | select(length > 0)
  ' "$1/manifest.json" || { echo 'review-wait needs the runner’s captured manifest and qualified pull' >&2; return 1; }
}

case "$mode" in
  --controls)
    [ "$#" -eq 0 ] || exit 2
    subject=$(git -C "$root" rev-parse HEAD)
    evidence=$(mktemp -d "${TMPDIR:-/tmp}/forward-judge-controls.XXXXXXXX")
    python3 -B "$reader" controls "$subject" "$evidence" >/dev/null
    if [ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ]; then
      jq -r '.controls[].control' "$evidence/summary.json" >>"$LEGION_E2E_CASE_RECEIPTS"
    fi
    jq -c . "$evidence/summary.json"
    ;;
  --review-fixture)
    [ "$#" -eq 1 ] && [ -n "${STAGING_RUN_BASE_BRANCH:-}" ] &&
      git check-ref-format "refs/heads/$STAGING_RUN_BASE_BRANCH" ||
      { echo 'usage: set STAGING_RUN_BASE_BRANCH, then run forward-judge.sh --review-fixture NEW_DIRECTORY' >&2; exit 2; }
    proof_base=$STAGING_RUN_BASE_BRANCH
    . "$root/scripts/e2e/lib/forward-judge-scenario.sh"
    forward_judge_documents review-wait "$1"
    ;;
  --review-hold | --review-release)
    [ "$#" -eq 1 ] ||
      { printf 'usage: forward-judge.sh %s STAGING_RUN_DIRECTORY\n' "$mode" >&2; exit 2; }
    run=$(realpath -e -- "$1")
    base=$(review_base "$run")
    if [ "$mode" = --review-hold ]; then
      python3 -B "$reader" review-hold review-wait "$run/snapshots/before-review" --base-branch "$base"
    else
      python3 -B "$reader" case review-wait "$run/snapshots/end" --base-branch "$base"
    fi
    ;;
  --compose)
    [ "$#" -eq 4 ] ||
      { echo 'usage: forward-judge.sh --compose SUBJECT SINGLE_NODE_DIRECTORY STAGING_RUN_DIRECTORY OUTPUT_JSON' >&2; exit 2; }
    run=$(realpath -e -- "$3")
    base=$(review_base "$run")
    python3 -B "$reader" compose "$1" "$2" --review-run "$run" --base-branch "$base" --output "$4"
    ;;
  --live)
    [ "$#" -ge 2 ] && [ "$1" = --source ] ||
      { echo 'usage: forward-judge.sh --live --source CHECKOUT [--kit DIR] [--case NAME]' >&2; exit 2; }
    subject=$(git -C "$2" rev-parse HEAD)
    evidence=${SINGLE_NODE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/forward-judge-live.XXXXXXXX")}
    mkdir -p "$evidence"
    evidence=$(realpath -e "$evidence")
    mkdir "$evidence/controls"
    python3 -B "$reader" controls "$subject" "$evidence/controls" >/dev/null
    status=0
    SINGLE_NODE_EVIDENCE_DIR="$evidence" bash "$root/scripts/e2e/single-node-acceptance.sh" \
      --scenario v-forward-judge "$@" >&2 || status=$?
    if [ "$status" -ne 0 ]; then
      if [ ! -s "$evidence/summary.json" ]; then
        python3 -B "$reader" summarize "$subject" "$evidence" >/dev/null || true
      fi
      jq -c --argjson exit "$status" '.kind = "incomplete" | .exit = $exit' "$evidence/summary.json" |
        tee "$evidence/incomplete.json"
    else
      cat "$evidence/summary.json"
    fi
    exit "$status"
    ;;
  *) echo 'usage: forward-judge.sh [--controls] | --live --source CHECKOUT [--kit DIR] [--case NAME] | --review-fixture NEW_DIRECTORY | --review-hold RUN_DIR | --review-release RUN_DIR | --compose SUBJECT SINGLE_NODE_DIR STAGING_RUN_DIR OUTPUT_JSON' >&2; exit 2 ;;
esac
