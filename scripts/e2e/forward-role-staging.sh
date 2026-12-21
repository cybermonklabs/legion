#!/usr/bin/env bash
# Exercises one forward role through the shared staging runner; no local daemon credentials.
set -euo pipefail

if [ "$#" != 2 ]; then
  printf 'usage: %s <retro|merger|review-wait|required-check> <new-private-run-dir>\n' "$0" >&2
  exit 2
fi
case_name=$1
case $case_name in retro | merger | review-wait | required-check) ;; *) exit 2 ;; esac
: "${STAGING_RUN_DISPATCH_URL:?staging Dispatch URL required}"
: "${STAGING_RUN_PROJECT:?scratch staging project required}"
: "${STAGING_RUN_REPOSITORY:?staging test repository required}"
: "${STAGING_RUN_BROKER_URL:?staging broker URL required}"
: "${STAGING_FORWARD_BASE:?protected test base branch required}"
: "${STAGING_FORWARD_CHECK:?required staging test status context required}"
: "${STAGING_RUN_TRANSCRIPT_READER:?staging transcript reader required}"
: "${STAGING_RUN_CONTROLLER_READER:?staging daemon receipt reader required}"
# Refuse ordinary Dispatch configuration, production, and an ambiguous Git remote before writing.
if ! [[ $STAGING_RUN_DISPATCH_URL =~ ^https://dispatch\.staging\.[A-Za-z0-9.-]+/?$ &&
        $STAGING_RUN_REPOSITORY =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+-staging-sandbox$ &&
        $STAGING_FORWARD_BASE =~ ^[A-Za-z0-9._/-]+$ ]]; then
  echo 'refusing a target outside staging or an invalid test base branch' >&2
  exit 2
fi
root=$(git rev-parse --show-toplevel)
runner=$root/scripts/e2e/staging-run.ts
[ -r "$runner" ] || { echo 'the shared staging runner is not in this checkout' >&2; exit 2; }
run_dir=$(realpath -m -- "$2")
[ ! -e "$run_dir" ] && [ ! -L "$run_dir" ] || { echo 'run directory must not exist' >&2; exit 2; }
umask 077
input_dir=$(mktemp -d)
issue=''
recorded=0
cleanup() {
  local rc=$?
  trap - EXIT
  if [ -n "$issue" ]; then
    if [ "$recorded" = 1 ]; then run cleanup || rc=1; else run cleanup --abort || rc=1; fi
  fi
  rm -f -- "$input_dir/spec.md" "$input_dir/plan.md" "$input_dir/base-rules.json"
  rmdir -- "$input_dir"
  exit "$rc"
}
trap cleanup EXIT
# Exchange and authorization live in the staging runner and the pod's GitHub identity.
run() { bun "$runner" "$1" --run-dir "$run_dir" "${@:2}"; }
repo=$STAGING_RUN_REPOSITORY
base=$STAGING_FORWARD_BASE
check=$STAGING_FORWARD_CHECK
base_head=$(gh api "repos/$repo/branches/$base" --jq .commit.sha)
[[ $base_head =~ ^[0-9a-f]{40}$ ]]
# Read the actual branch rules. Do not change shared protection or create a substitute repo.
gh api "repos/$repo/rules/branches/$base" >"$input_dir/base-rules.json"
jq -e --arg context "$check" '[.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[]? | .context] | index($context)!=null' "$input_dir/base-rules.json" >/dev/null
if [ "$case_name" = review-wait ]; then
  jq -e 'any(.[]; .type=="pull_request" and .parameters.required_approving_review_count > 0)' "$input_dir/base-rules.json" >/dev/null
fi

spec=$input_dir/spec.md
plan=$input_dir/plan.md
role=merger
steps='implementer tester reviewer acceptance:owner'
if [ "$case_name" = retro ]; then role=implementer; fi
# The deployed reviewer must not provide the GitHub review in this row. The owner still accepts.
if [ "$case_name" = review-wait ]; then steps='implementer tester acceptance:owner'; fi
cat >"$spec" <<'END'
## Goal

Change the startup message of the test service so it prints its name on startup. Use the pull request already linked to this test issue. Do not open a separate pull request. The acceptance criterion is the startup name in `forward-stage-start.txt`; it does not add any requirement for service health.
END
printf ':::plan_task{#forward-stage steps="%s"}\nCheck the linked change prints the service name at startup, and finish the ordinary workflow.\n:::\n' "$steps" >"$plan"
issue=$(run create --case "forward-$case_name" --spec-file "$spec" --plan-file "$plan" | jq -er .issue)
[[ $issue =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]]
cp -- "$input_dir/base-rules.json" "$run_dir/base-rules.json"
branch=legion/$issue
# Use GitHub's real Git data route. A single commit contains both the approved startup change
# and a distinct health defect, so a failure cannot be explained by an unmergeable head.
base_tree=$(gh api "repos/$repo/git/commits/$base_head" --jq .tree.sha)
tree=$(jq -n --arg base "$base_tree" '{base_tree:$base,tree:[{path:"forward-stage-start.txt",mode:"100644",type:"blob",content:"forward staging service\n"},{path:"forward-stage-health.txt",mode:"100644",type:"blob",content:"warming\n"}]}' |
  gh api --method POST "repos/$repo/git/trees" --input - --jq .sha)
head=$(jq -n --arg tree "$tree" --arg base "$base_head" --arg issue "$issue" '{message:("Staging forward proof for "+$issue),tree:$tree,parents:[$base]}' |
  gh api --method POST "repos/$repo/git/commits" --input - --jq .sha)
[[ $head =~ ^[0-9a-f]{40}$ ]]
ref=$(gh api --method POST "repos/$repo/git/refs" -f "ref=refs/heads/$branch" -f "sha=$head" --jq .ref)
[ "$ref" = "refs/heads/$branch" ]
run track-branch --name "$branch"
pr=$(gh api --method POST "repos/$repo/pulls" -f "title=$issue: exercise forward role" -f "head=$branch" -f "base=$base" \
  -f "body=Test issue $issue. The startup message is correct. Health is a separate defect: forward-stage-health.txt reports warming when the running service should report ready." --jq .number)
[[ $pr =~ ^[0-9]+$ ]]
run track-pr --number "$pr"
# The base's successful check is a condition of the refusal case, not an assertion about the change.
if [ "$case_name" = required-check ]; then
  gh api "repos/$repo/commits/$base_head/status" | jq -e --arg check "$check" 'any(.statuses[]; .context==$check and .state=="success")' >/dev/null
fi
gh api --method POST "repos/$repo/statuses/$head" -f "context=$check" -f state=success -f 'description=Staging forward fixture at the pinned head' >/dev/null
if [ "$case_name" = required-check ]; then
  # Hold the merger on the existing merge-window route until the failing required result is set.
  merge_window=$(gh api --method POST "repos/$repo/check-runs" -f name=merge-window -f "head_sha=$head" -f status=in_progress --jq .id)
  [[ $merge_window =~ ^[0-9]+$ ]]
fi
run capture --label before
run start
run watch --until-role "$role" >"$run_dir/role.json"
if [ "$case_name" = required-check ]; then
  gh api --method POST "repos/$repo/statuses/$head" -f "context=$check" -f state=failure -f 'description=The required staging check fails only on the proposed change' >/dev/null
  gh api --method PATCH "repos/$repo/check-runs/$merge_window" -f status=completed -f conclusion=success >/dev/null
fi
# Never count an arbitrary early message as the case outcome. Read each new event once.
bound=${STAGING_FORWARD_TIMEOUT:-2400}
[[ $bound =~ ^[1-9][0-9]{0,4}$ ]]
deadline=$((SECONDS + bound))
after=$(jq -er '[.[].seq] | max // 0' "$run_dir/snapshots/before/events.json")
matched=0
while [ "$SECONDS" -lt "$deadline" ]; do
  run watch --until-event message.created --after-seq "$after" --timeout "$((deadline - SECONDS))" >"$run_dir/outcome.json"
  after=$(jq -er '.seq' "$run_dir/outcome.json")
  if jq -e --arg issue "$issue" --arg kind "$case_name" --arg check "$check" '
    .issue_key == $issue and (.payload.body // "" | ascii_downcase |
      if $kind == "required-check" then contains("back to") and contains($check|ascii_downcase) and contains("forward-stage-health")
      elif $kind == "review-wait" then contains("review") and contains("wait")
      else contains("next change") and contains("forward-stage-health") end)
  ' "$run_dir/outcome.json" >/dev/null; then
    matched=1
    break
  fi
done
[ "$matched" = 1 ] || { echo "no matching persisted observation for $case_name" >&2; exit 1; }
run capture --label after
case $case_name in
  retro | merger)
    kind=$([ "$case_name" = retro ] && echo retro || echo merge)
    jq -e --arg issue "$issue" --arg kind "$kind" '
      .issue == $issue and
      ([.tasks[]?.steps[]? | select(.kind == $kind and .result == "passed")] | length) == 1 and
      ([.tasks[]?.steps[]? | select((.kind == "retro" or .kind == "merge") and .returned_to != null)] | length) == 0
    ' "$run_dir/snapshots/after/steps.json" >/dev/null
    ;;
  review-wait)
    jq -e --arg issue "$issue" '
      .issue == $issue and
      ([.tasks[]?.steps[]? | select(.kind == "merge" and (.result == "passed" or .returned_to != null))] | length) == 0
    ' "$run_dir/snapshots/after/steps.json" >/dev/null
    ;;
  required-check)
    jq -e --arg issue "$issue" '
      .issue == $issue and
      ([.tasks[]?.steps[]? | select(.kind == "merge" and .result == "failed" and .returned_to != null)] | length) == 1
    ' "$run_dir/snapshots/after/steps.json" >/dev/null
    ;;
esac
recorded=1
printf 'Forward staged records: %s\n' "$run_dir"
