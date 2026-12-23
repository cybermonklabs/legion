#!/usr/bin/env bash
# Run the offline checker against private, synthetic copies of the writer's capture files.
set -euo pipefail
umask 077

here=$(cd -- "${BASH_SOURCE[0]%/*}" && pwd)
checker=$here/forward-role-staging-check.sh
[[ -f $checker ]] || { printf 'Missing forward evidence checker: %s\n' "$checker" >&2; exit 1; }

jq_bin=$(type -P jq)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
run_dir=$work/private\ run
before=$run_dir/snapshots/before/events.json
after=$run_dir/snapshots/after/steps.json
outcome=$run_dir/outcome.json
mkdir -p -- "$work/bin" "${before%/*}" "${after%/*}"
ln -s -- "$jq_bin" "$work/bin/jq"
issue=ACME-42
check_context='Staging / Verify'

fixture() {
  local body steps
  case $1 in
    retro)
      body='Next change: fix forward-stage-health.'
      steps='[{"kind":"retro","result":"passed"}]'
      ;;
    merger)
      body='Next change: fix forward-stage-health.'
      steps='[{"kind":"merge","result":"passed"}]'
      ;;
    review-wait)
      body='Waiting for review before merge.'
      steps='[{"kind":"merge","result":null}]'
      ;;
    required-check)
      body='Back to implementation: STAGING / VERIFY failed; fix forward-stage-health.'
      steps='[{"kind":"merge","result":"failed","returned_to":"implementer"}]'
      ;;
  esac
  # The newest entry is not the last entry in this snapshot.
  printf '%s\n' '[{"seq":10,"type":"issue.updated","issue_key":"ACME-42"},{"seq":4,"type":"issue.created","issue_key":"ACME-42"}]' >"$before"
  jq -n --arg issue "$issue" --arg body "$body" \
    '{seq:11,type:"message.created",issue_key:$issue,payload:{body:$body}}' >"$outcome"
  jq -n --arg issue "$issue" --argjson steps "$steps" '{issue:$issue,tasks:[{steps:$steps}]}' >"$after"
}

patch_capture() {
  local file=$1 expression=$2
  jq "$expression" "$file" >"$work/changed.json"
  mv -- "$work/changed.json" "$file"
}

expect_status() {
  local expected=$1 label=$2 case_name=$3 actual output
  shift 3
  local args=(--run-dir "$run_dir" --case "$case_name" --issue "$issue")
  if [[ $case_name == required-check ]]; then args+=(--check-context "$check_context"); fi
  # Run from outside the checkout with no staging environment, GitHub CLI, or writer tools.
  if output=$(cd -- "$work" && env -i "PATH=$work/bin" "$BASH" "$checker" "${args[@]}" "$@" 2>&1); then
    actual=0
  else
    actual=$?
  fi
  if [[ $actual != "$expected" ]]; then
    printf '%s: expected exit %s, got %s\n%s\n' "$label" "$expected" "$actual" "$output" >&2
    exit 1
  fi
  printf 'ok - %s\n' "$label"
}

reject_change() {
  local case_name=$1 label=$2 file=$3 expression=$4
  fixture "$case_name"
  patch_capture "$file" "$expression"
  expect_status 1 "$label" "$case_name"
}

# Break the exact evidence each assertion is supposed to use, before the passing controls.
for file in "$before" "$outcome" "$after"; do
  fixture retro
  rm -- "$file"
  expect_status 1 "missing ${file#"$run_dir/"}" retro
done
reject_change retro 'baseline is not an event array' "$before" '{}'
reject_change retro 'baseline is empty' "$before" '[]'
reject_change retro 'baseline belongs to another issue' "$before" 'map(.issue_key = "ACME-43")'
reject_change retro 'baseline sequence is not numeric' "$before" '.[0].seq = "10"'
reject_change retro 'outcome sequence is older than the baseline maximum' "$outcome" '.seq = 7'
reject_change retro 'outcome sequence equals the baseline maximum' "$outcome" '.seq = 10'
reject_change retro 'outcome is not a message creation' "$outcome" '.type = "comment.created"'
reject_change retro 'outcome names a different issue' "$outcome" '.issue_key = "ACME-43"'
reject_change retro 'next change does not identify the planted defect' "$outcome" '.payload.body = "Next change: fix startup."'
reject_change retro 'after snapshot names a different issue' "$after" '.issue = "ACME-43"'
reject_change retro 'retro has no passed retro step' "$after" '.tasks[0].steps[0].result = "failed"'
reject_change retro 'retro has duplicate passed retro steps' "$after" '.tasks[0].steps += .tasks[0].steps'
reject_change retro 'retro returned despite reporting success' "$after" '.tasks[0].steps[0].returned_to = "implementer"'
reject_change merger 'merger passed retro instead of merge' "$after" '.tasks[0].steps[0].kind = "retro"'
reject_change merger 'merger has a returned retro step' "$after" '.tasks[0].steps += [{kind:"retro",returned_to:"implementer"}]'
reject_change review-wait 'review outcome does not say it is waiting' "$outcome" '.payload.body = "Review complete."'
reject_change review-wait 'review wait cannot be inferred from a missing task list' "$after" 'del(.tasks)'
reject_change review-wait 'review wait requires a recorded merge step' "$after" '.tasks[0].steps = []'
reject_change review-wait 'review wait cannot pass the merge step' "$after" '.tasks[0].steps[0].result = "passed"'
reject_change review-wait 'review wait cannot return the merge step' "$after" '.tasks[0].steps[0].returned_to = "implementer"'
reject_change required-check 'return names a different check context' "$outcome" '.payload.body = "Back to implementation: Other check failed; fix forward-stage-health."'
reject_change required-check 'return omits the planted defect' "$outcome" '.payload.body = "Back to implementation: Staging / Verify failed."'
reject_change required-check 'failed check did not return the merge step' "$after" 'del(.tasks[0].steps[0].returned_to)'
reject_change required-check 'failed check returned multiple merge steps' "$after" '.tasks[0].steps += .tasks[0].steps'
expect_status 2 'unknown forward case' unknown

for case_name in retro merger review-wait required-check; do
  fixture "$case_name"
  cp -r -- "$run_dir" "$work/unchanged"
  expect_status 0 "$case_name accepts its captured evidence" "$case_name"
  diff -r -- "$work/unchanged" "$run_dir"
  rm -r -- "$work/unchanged"
done
