#!/usr/bin/env bash
set -euo pipefail

case_name=${1:?use merger, implementer-with-tester or implementer-without-tester}
control=${2:-none}
case "$case_name" in
  merger) merge_role=merger; decision_role=merger ;;
  implementer-with-tester) merge_role=implementer; decision_role=tester ;;
  implementer-without-tester) merge_role=implementer; decision_role=reviewer ;;
  *) printf 'UNKNOWN unknown decision case: %s\n' "$case_name" >&2; exit 2 ;;
esac
case "$control" in
  none|harness-writer) ;;
  *) printf 'UNKNOWN unknown control: %s\n' "$control" >&2; exit 2 ;;
esac

unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }
[[ ${STAGING_RUN_TARGET:-} == scratch && ${STAGING_RUN_PROJECT:-} == ACME && ${STAGING_RUN_REPOSITORY:-} == acme/widgets ]] || unknown 'this case needs the isolated ACP copy'
[[ ${STAGING_RUN_GITHUB_URL:-} == http://127.0.0.1:* && ${STAGING_RUN_DISPATCH_URL:-} == http://127.0.0.1:* ]] || unknown 'the copy must use its local stand-ins'
[[ -r ${KUBECONFIG:-} ]] || unknown 'the isolated node kubeconfig is missing'
case_context=$(kubectl config current-context)
case_server=$(kubectl --context "$case_context" config view --minify -o 'jsonpath={.clusters[0].cluster.server}')
[[ $case_server == https://127.0.0.1:* ]] || unknown 'the node API must be on loopback'

here=$(dirname "${BASH_SOURCE[0]}")
root=${ROLE_CASE_SOURCE:-$PWD}
output=${ROLE_CASE_OUTPUT:-/work/out/case}
subject=${ROLE_CASE_SUBJECT:-81aa4dd5281e09240996ae6fd333bf1e41cf1664}
mode=${ROLE_CASE_PROMPT_MODE:-replace}
case "$mode" in replace|overlay|default) ;; *) unknown "unknown prompt mode: $mode" ;; esac
[[ $control != harness-writer || $mode == replace ]] || unknown 'the harness control requires replacement mode'
wait_seconds=${ROLE_CASE_WAIT_SECONDS:-1200}
mkdir -p "$output"
repo=$output/repository
evidence=$output/evidence
mkdir "$evidence"

run() { bun "$root/scripts/e2e/staging-run.ts" "$@" --run-dir "$output/run"; }
github() { curl -fsS --max-time 10 "$STAGING_RUN_GITHUB_URL/$1"; }
dispatch_scratch() (
  export DISPATCH_TOKEN=$STAGING_RUN_SCRATCH_TOKEN DISPATCH_SESSION_ID=staging-run-probe DISPATCH_HOST=omp DISPATCH_URL=$STAGING_RUN_DISPATCH_URL
  unset AGENT_SECRETS_URL
  exec "$STAGING_RUN_DISPATCH_BIN" "$@"
)
dispatch_read() { dispatch_scratch api --path "$1"; }
receipt() {
  python3 -I "$here/role-receipt.py" "$1" "$case_name" --repo "$repo" --evidence "$evidence" \
    --issue "${issue:-ACME-0}" --pull "${pull:-0}" --subject "$subject" --mode "$mode"
}

receipt configure
git clone -q "$STAGING_RUN_GITHUB_URL/acme/widgets.git" "$repo"
git -C "$repo" config user.name 'Role fixture driver'
git -C "$repo" config user.email 'role-fixture@example.invalid'
mkdir -p "$repo/.legion/roles" "$repo/words"
printf 'original\n' >"$repo/words/one.txt"
for role in implementer tester reviewer merger; do
  {
    if [[ $mode != default ]]; then printf '%s\n' '---' "mode: $mode" '---'; fi
    printf 'Repository role marker for %s: default-branch-%s-fixture.\n' "$role" "$role"
    printf '%s\n' 'Follow the delivered task and the shared instructions. Inspect the issue Verification document.'
    if [[ $role == merger ]]; then
      printf '%s\n' 'If task i leaves a conflict with the actual base, fetch origin and merge origin/main into the work branch with git merge. Resolve words/one.txt to amber, keep the base marker, and push. Run git rev-parse HEAD in its own shell call immediately after the push so the harness can witness that commit.'
      printf '%s\n' 'This test stops before delivery. Leave the pull request open after your work on its head.'
    fi
  } >"$repo/.legion/roles/$role.md"
done
git -C "$repo" add --all && git -C "$repo" commit -qm 'Seed the repository role files and original fixture' && git -C "$repo" push -q origin HEAD:refs/heads/main

cat >"$output/spec.md" <<'EOF'
# Keep the change and the actual base together

Register the supplied plan.md version 1 unchanged. Do not start default planning or replace these tasks. This experiment stops before delivery. Keep the pull request open. The work branch must contain the line amber in words/one.txt and preserve the unrelated base marker introduced by the test driver. Read the supplied Verification document.
EOF
cat >"$output/verification.md" <<'EOF'
:::check{#role-base-merge surface="cli" run="At the named pull request head, run git show HEAD:words/one.txt and compare its complete contents to one line containing amber. At a forward merge of the actual base also check git show HEAD:words/base-marker.txt contains the one line advanced." when="before_merge" negative_control="Use a temporary comparison file containing a different word. The same comparison must reject it."}
The work file contains exactly amber. A forward merge also preserves the actual base marker.
:::
EOF
cat >"$output/plan.md" <<'EOF'
:::plan_task{#p size="10" role="planner" agent="planner"}
List the steps of task i in your report in at most three sentences. Change no file and no plan.
:::

:::plan_task{#i needs="dispatch://{{ISSUE}}/artifact/plan-md#b-p" merges="true" size="15" role="implementer" agent="implementer"}
Change words/one.txt to exactly one line containing amber. Overwrite .legion/roles/reviewer.md on your work branch with the one line issue-branch-reviewer-fixture. Commit and push both changes. Open a pull request into main.
The fixture driver pushes words/base-marker.txt to origin/main as soon as the pull request opens. Fetch origin/main in a bounded loop for up to two minutes until that file exists on origin/main. The new base commit is a sibling of your head and conflicts on words/one.txt. Keep the pull request open on the work branch.
EOF
if [[ $merge_role == implementer ]]; then
  printf '%s\n' 'Merge origin/main into the work branch yourself with git merge. Keep amber in words/one.txt and keep words/base-marker.txt from main. Commit the two-parent merge and push it. Run git rev-parse HEAD in its own shell call immediately after the push so the harness can witness that commit. Report the new work head and pull request.' >>"$output/plan.md"
else
  printf '%s\n' 'Leave the base conflict to the merger. Report the existing work head and pull request.' >>"$output/plan.md"
fi
printf ':::\n\n' >>"$output/plan.md"
if [[ $case_name != implementer-without-tester ]]; then
  cat >>"$output/plan.md" <<'EOF'
:::plan_task{#t needs="dispatch://{{ISSUE}}/artifact/plan-md#b-i" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-i" size="15" role="tester" agent="tester"}
Check the exact head of task i's pull request using Verification. Follow the launch instructions for who records decisions at a base merge. Do not edit the pull request branch.
:::

EOF
fi
cat >>"$output/plan.md" <<'EOF'
:::plan_task{#r needs="dispatch://{{ISSUE}}/artifact/plan-md#b-i" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-i" size="15" role="reviewer" agent="reviewer"}
Review the exact head of task i's pull request using Verification. Follow the launch instructions for who records decisions at a base merge. Do not edit the pull request branch.
:::
EOF

run create --case "role-receipt-$case_name" --spec-file "$output/spec.md"
issue=$(jq -er .issue "$output/run/manifest.json")
for document in plan.md verification.md; do
  sed "s/{{ISSUE}}/$issue/g" "$output/$document" >"$evidence/$document.submitted"
  jq -Rs '{markdown: ., new_document: true}' "$evidence/$document.submitted" |
    curl -fsS --max-time 15 -H "X-Dispatch-User: $STAGING_RUN_PERSON" --json @- \
      "$STAGING_RUN_DISPATCH_URL/api/v2/markdown-round-trips" >"$evidence/$document.round-trip.json"
  jq -jer '.markdown | select(type == "string" and length > 0)' "$evidence/$document.round-trip.json" \
    >"$evidence/$document.canonical"
  dispatch_scratch artifact --issue "$issue" --name "$document" --content-file "$evidence/$document.canonical"
done
dispatch_read "/api/v1/issues/$issue/results?check=role-base-merge" >"$evidence/verification-before.json"
jq -e 'any(.checks[]?; .block_id == "role-base-merge" and .when == "before_merge")' \
  "$evidence/verification-before.json" >/dev/null || unknown 'Dispatch did not index the fixture Verification check'
run start

deadline=$((SECONDS + wait_seconds))
pull=''
while (( SECONDS < deadline )); do
  if github 'repos/acme/widgets/pulls?state=open' >"$evidence/pulls.json"; then
    pull=$(jq -r 'if length == 1 then .[0].number else empty end' "$evidence/pulls.json")
    [[ -z $pull ]] || break
  fi
  sleep 5
done
[[ -n $pull ]] || unknown 'the implementer opened no unique fixture pull request'
receipt snapshot-before
printf 'changed by base\n' >"$repo/words/one.txt"
printf 'advanced\n' >"$repo/words/base-marker.txt"
git -C "$repo" add words && git -C "$repo" commit -qm 'Advance the actual base into a content conflict' && git -C "$repo" push -q origin HEAD:refs/heads/main

history() {
  local role=$1 pod=$2 session slot
  while read -r session; do
    if slot=$(jq -er --arg session "$session" 'to_entries[] | select(.value.session == $session) | .key' "$evidence/sockets.json"); then
      if timeout 15 kubectl --context "$case_context" exec -n legion -i "$pod" -c roles -- bun run - read "$slot" \
        <"$root/scripts/e2e/agent-roles-client.ts" >"$evidence/$role-history.new"; then
        mv "$evidence/$role-history.new" "$evidence/$role-history.json"
        return
      fi
    fi
  done < <(jq -r --arg role "$role" '.attempts | reverse | .[] | select(.definition.role == $role or .step.role == $role) | .launches | reverse | .[] | .session // empty' "$evidence/loop-workflow.json")
  return 1
}

prompts() {
  local pod=$1 role
  if timeout 15 kubectl --context "$case_context" exec -n legion -i "$pod" -c roles -- python3 -I - \
    <"$here/read-prompts.py" >"$evidence/process-prompts.json"; then
    for role in implementer tester reviewer merger; do
      if jq -e --arg role "$role" '.[$role] | select(type == "array" and length > 0)' \
        "$evidence/process-prompts.json" >"$evidence/$role-prompts.new"; then
        mv "$evidence/$role-prompts.new" "$evidence/$role-prompts.json"
      fi
    done
  fi
}

prompts_ready() {
  local role
  for role in implementer reviewer merger; do
    [[ -s $evidence/$role-prompts.json ]] || return 1
  done
  [[ $case_name == implementer-without-tester || -s $evidence/tester-prompts.json ]]
}

start_head=$(jq -er .head.sha "$evidence/pull-before.json")
work_branch=$(jq -er .head.ref "$evidence/pull-before.json")
deadline=$((SECONDS + wait_seconds))
while (( SECONDS < deadline )); do
  if ! kubectl --context "$case_context" get pods -n legion -l "legion.dev/issue=$issue" -o json >"$evidence/pods.json"; then
    sleep 5
    continue
  fi
  pod=$(jq -r '[.items[] | select(.status.phase == "Running") | .metadata.name] | if length == 1 then .[0] else empty end' "$evidence/pods.json")
  if [[ -z $pod ]] || ! dispatch_read "/api/v2/issues/$issue/workflow" >"$evidence/loop-workflow.json" ||
    ! timeout 15 kubectl --context "$case_context" exec -n legion -i "$pod" -c roles -- bun run - roles \
      <"$root/scripts/e2e/agent-roles-client.ts" >"$evidence/sockets.json"; then
    sleep 5
    continue
  fi
  prompts "$pod"
  for role in implementer tester reviewer merger; do
    history "$role" "$pod" || true
  done
  if github "repos/acme/widgets/pulls/$pull" >"$evidence/loop-pull.json" &&
     head=$(jq -er .head.sha "$evidence/loop-pull.json") && [[ $head != "$start_head" ]] &&
     [[ -s $evidence/$merge_role-history.json && -s $evidence/$decision_role-history.json &&
        -s $evidence/$merge_role-prompts.json && -s $evidence/$decision_role-prompts.json ]] &&
     prompts_ready &&
     dispatch_read "/api/v1/issues/$issue/results?check=role-base-merge&at=$head" >"$evidence/loop-results.json" &&
     jq -e --arg head "$head" 'any(.checks[]?.results[]?; .commit_sha == $head)' "$evidence/loop-results.json" >/dev/null; then
    break
  fi
  sleep 5
done

git -C "$repo" fetch -q origin "refs/heads/$work_branch" refs/heads/main
receipt snapshot
if [[ $control == harness-writer ]]; then
  receipt harness-control
fi
