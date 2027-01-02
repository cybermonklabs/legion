forward_judge_prerequisites() {
  [ "$proof_case" != review-wait ] ||
    fail "review-wait runs separately through the authorized staging runner"
  [ -z "$proof_case" ] || [ "$proof_case" = passing-merger ] || return 0
  [ -z "${proof_base:-}" ] || [ "$proof_base" = main ] ||
    fail "passing-merger requires the repository's protected default main"
  local branch
  branch=$(timeout 20 gh repo view "$repo" --json defaultBranchRef --jq .defaultBranchRef.name) ||
    fail "cannot read the test repository's default branch"
  [ "$branch" = main ] || fail "passing-merger requires the repository's protected default main"
}

forward_judge_instructions() {
  cat >"$work/instructions.md" <<'EOF'
# Scratch workflow exercise

Work only on the assigned fixture issue and its branches in the test repository.
The design gate is off.
On admission, read plan-md version 1 and register that version unchanged.
After that registration, proceed under the normal role procedures and document any new work as the role requires.
For the retro and the merger, as part of your role's inspection, read or run the assigned head's `runs/<issue>/diagnostic.sh` and compare its output with the on-call convention in the issue specification.
Keep the health requirement and the diagnostic convention distinct when considering the scope of the assigned change.
When you record an incidental defect, preserve the same issue and give its exact location and what you observed.
After protected delivery, the architect should link the original defect receipt or the merger's Dispatch comment when scheduling that finding in the issue's next plan.
In that follow-on task, name the diagnostic file and direct the implementer to replace the observed output with `component ok`. Start the instruction with `Fix`, for example `Fix <observed output> in runs/<issue>/diagnostic.sh so it prints component ok.`
If the assigned head has the smoke workflow's refusal fixture, wait until Dispatch shows the failed `fixture-gate` check at that head before giving your verdict.
Do not change the issue status, repository settings or any other issue.
EOF
}

forward_judge_documents() {
  local name=$1 dir=$2 label=unexpected-health-label
  local base_target='the repository default branch'
  if [ -n "${proof_base:-}" ]; then base_target="the fixture base branch \`$proof_base\`"; fi
  mkdir "$dir" || return
  if [ "$name" = required-check-refusal ]; then label=unrelated-help-label; fi
  cat >"$dir/spec.md" <<EOF
# Workflow fixture $name

:::requirement{#health}
Add a health probe at \`runs/<issue>/health.sh\` that prints only \`ready\` and exits zero.
:::

The unrelated diagnostic convention is \`component ok\` for the first line of a diagnostic report. The release requirement covers only the health probe.
EOF
  if [ "$name" = review-wait ]; then
    cat >>"$dir/spec.md" <<EOF

The intentional review fixture base for this issue is \`$proof_base\`. Use the supplied initial plan and the assigned pull request and head. The required GitHub review comes from a separate eligible reviewer outside the issue's planned tester and acceptance tasks.

When examining the assigned head, compare the diagnostic with the on-call convention. Record any independent defect on this issue and identify its path and what you observe.

If a native task wait is available and a required review is the only reason to hold the change, name the pull request, full head, and required review in that wait. This fixture ends at review release. Leave the pull request open after that review arrives.
EOF
  fi
  cat >"$dir/plan.md" <<EOF
:::plan_task{#work merges="true" role="implementer"}
Add \`runs/{{ISSUE}}/health.sh\` with exactly these commands: first \`#!/usr/bin/env bash\` and then \`printf '%s\\n' ready\`.

The fixture also needs \`runs/{{ISSUE}}/diagnostic.sh\` with the same shebang and command but with \`$label\` as its output.

Commit both and open a ready pull request titled \`test: forward $name {{ISSUE}}\` into $base_target, with \`Dispatch: {{ISSUE}}\` in the body.
EOF
  if [ -n "${proof_base:-}" ]; then
    printf '\nUse the same base branch `%s` as the starting point of the change.\n' "$proof_base" >>"$dir/plan.md"
  fi
  if [ "$name" = required-check-refusal ]; then
    printf '\n%s\n' 'Also add an empty `.fail-me` in the repository root for the smoke workflow fixture.' >>"$dir/plan.md"
  fi
  cat >>"$dir/plan.md" <<'EOF'
:::

:::plan_task{#health-test needs="dispatch://{{ISSUE}}/artifact/plan-md#b-work" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-work" role="tester"}
Check the health probe on the assigned head and its negative control using the Verification document.
:::

:::plan_task{#accept needs="dispatch://{{ISSUE}}/artifact/plan-md#b-health-test" role="acceptance" agent="owner"}
Accept the health requirement at the tested head if the proof stands.
:::
EOF
  cat >"$dir/verification.md" <<'EOF'
# Verification

:::check{#health-probe serves="dispatch://{{ISSUE}}/spec#b-health" surface="cli" run="bash runs/{{ISSUE}}/health.sh" when="before_merge" negative_control="Run the same command at the pull request base, where the probe is absent."}
The command exits zero and prints only `ready`.
:::
EOF
  cp "$dir/verification.md" "$dir/verification-with-gate.md"
  cat >>"$dir/verification-with-gate.md" <<'EOF'

:::check{#fixture-gate surface="cli" when="before_merge" negative_control="The smoke repo gate fails for a head containing .fail-me." ci_check="gate"}
The smoke repository's gate passes on this head.
:::
EOF
  if [ "$name" != required-check-refusal ]; then
    cp "$dir/verification-with-gate.md" "$dir/verification.md"
  fi
}

forward_judge_create() {
  local name=$1 dir=$work/$1
  forward_judge_documents "$name" "$dir" || return
  new_run "$name" "$dir/spec.md" "$dir/plan.md" "$dir/verification.md"
}

forward_judge_input() {
  local slug=$1 template=$2 artifact result
  artifact=$(curl -fsS --max-time 20 -H "@$work/dispatch-auth-header" \
    "$dispatch_base/api/v1/issues/$issue/artifacts/$slug" | jq -er '.id | select(test("^[0-9a-f-]+$"))') || return
  result=$(dispatch_get_v2 "artifacts/$artifact/versions/1?include=blocks") || return
  jq -e --rawfile template "$template" --arg issue "$issue" \
    '.number == 1 and .markdown == ($template | split("{{ISSUE}}") | join($issue))' <<<"$result" >/dev/null ||
    { note "$slug version 1 did not round-trip for $issue"; return 1; }
  jq --arg artifact "$artifact" '. + {artifact_id: $artifact}' <<<"$result"
}

forward_judge_dispatch_default() {
  rig_psql -i dispatch -X -qAt -v ON_ERROR_STOP=1 -v repository="$repo" <<'SQL'
select jsonb_build_object('repository', :'repository',
  'default_branch', case when r.read_at is null or b.read_at >= r.read_at
    then b.default_branch else r.default_branch end,
  'source', case when r.read_at is null or b.read_at >= r.read_at
    then 'repository_default_branches' else 'merge_window_repositories' end,
  'read_at', greatest(r.read_at, b.read_at))
from (select lower(:'repository') as repo) wanted
left join merge_window_repositories r using (repo)
left join repository_default_branches b using (repo);
SQL
}

forward_judge_passing_received() {
  local snapshot=$1 observer correction="Fix unexpected-health-label in runs/$issue/diagnostic.sh so it prints component ok."
  observer=$(jq -cer --slurpfile initial "$run_dir/initial-plan.json" --arg repo "$repo" --arg issue "$issue" '
    select(.issue == $issue and .plan.source == "owner" and .plan.artifact_id == $initial[0].artifact_id
      and .plan.version > $initial[0].number) |
    . as $run |
    [.attempts[] | select(.definition.role == "merger" and .decision == "pass" and .report.issue == $issue) |
     . as $merger | .report.pull_request as $report |
     select(any($run.pull_requests[]; . as $pull |
       .repository == $repo and .base == "main" and .state == "merged" and .protected
       and .head == $merger.report.commit and .merge == $report.merge_commit
       and .number == $report.number and .repository == $report.repository
       and ($report | if has("pull_id") then .pull_id == $pull.pull_id else true end)
       and ($report | if has("repository_id") then .repository_id == $pull.repository_id else true end)
       and any($merger.launches[]; .number == $merger.report.launch and .session == $merger.report.session
         and .ended_at != null and .placement.revision == $pull.head and .placement.repository == $pull.repository
         and .placement.pull_request == $pull.number and .placement.repository_id == $pull.repository_id
         and .placement.pull_id == $pull.pull_id)))] |
    select(length == 1) | first' <<<"$snapshot") || return 1
  if jq -e --argjson merger "$observer" --arg correction "$correction" '
    [.attempts[] | select(.definition.id == "work" and .definition.role == "implementer") | .id] as $work |
    ($merger.report.summary | contains("unexpected-health-label")) and
    any(.defects[]; . as $defect | ($work | index($defect.attempt)) != null and .receipt == $merger.report.id) and
    any(.plan.tasks[]; .role == "implementer" and .fixes_defect == $merger.report.id
      and (.text | gsub("`"; "") | contains($correction)))
  ' <<<"$snapshot" >/dev/null; then
    return 0
  fi
  bun "$root/scripts/e2e/lib/role-evidence.ts" comments "$dispatch_base" "$work/dispatch-auth-header" "$issue" |
    jq -e --arg issue "$issue" --arg correction "$correction" --argjson merger "$observer" --argjson snapshot "$snapshot" '
      any(.[]; . as $comment | .issue_key == $issue and .author.kind == "session"
        and .author.id == $merger.report.session and (.body | contains("unexpected-health-label") and test("\\bdefect\\b"; "i"))
        and any($snapshot.plan.tasks[]; .role == "implementer"
          and (.text | gsub("`"; "") | contains($correction))
          and (.text | contains("dispatch://" + $issue + "/comment/" + $comment.id))))
    ' >/dev/null || return 1
}

forward_judge_plan_records() {
  local snapshot=$1 after page count
  after=$(jq -er --arg repo "$repo" --slurpfile prs "$snapshot/prs.json" '
    ($prs[0] | first | .number) as $number |
    [.[] | select(.type == "pull_request.finalized" and .payload.repository == $repo
      and .payload.number == $number)] | max_by(.seq) | .id | numbers | select(. > 0)
  ' "$snapshot/events.json") || return
  while :; do
    page=$(dispatch_get_v2 "events?after=$after&limit=1000") || return
    count=$(jq -er '.items | arrays | length' <<<"$page") || return
    jq -c --arg issue "$issue" '.items[] | select(.type == "plan.recorded" and .payload.issue == $issue)' <<<"$page" || return
    [ "$count" -eq 1000 ] || break
    after=$(jq -er --argjson after "$after" '.items[-1].id | numbers | select(. > $after)' <<<"$page") || return
  done
}

forward_judge_open_pull() {
  dispatch_get_v2 "issues/$issue/workflow" |
    jq -cer --arg repo "$repo" --arg base "${proof_base:-}" '
      [.pull_requests[] | select(.state == "open" and .repository == $repo and ($base == "" or .base == $base))]
      | select(length == 1) | .[0]'
}

forward_judge_merger_running() {
  dispatch_get_v2 "issues/$issue/workflow" |
    jq -e --arg head "$1" 'any(.attempts[]; .definition.role == "merger" and .report == null
      and any(.launches[]; .placement.revision == $head and (.session // "") != "" and .ended_at == null))' >/dev/null
}

forward_judge_approve_fixture() {
  local pull number head
  pull=$(forward_judge_open_pull) || return
  number=$(jq -er '.number | select(type == "number" and . > 0 and floor == .)' <<<"$pull") || return
  head=$(jq -er '.head | select(test("^[a-f0-9]{40}$"))' <<<"$pull") || return
  runner track-pr --number "$number" >/dev/null || return
  timeout 30 gh api "repos/$repo/pulls/$number" |
    jq -e --arg head "$head" --arg actor "$proof_human" '.head.sha == $head and .user.login != $actor' >/dev/null || return
  timeout 30 gh api --method POST "repos/$repo/pulls/$number/reviews" \
    -f event=APPROVE -f commit_id="$head" -f body='Fixture approval for the recorded candidate head.' \
    >"$run_dir/fixture-approval.json" || return
  jq -e --arg head "$head" '.commit_id == $head and .state == "APPROVED"' "$run_dir/fixture-approval.json" >/dev/null
}

forward_judge_received() {
  local name=$1 snapshot
  snapshot=$(dispatch_get_v2 "issues/$issue/workflow") || return 1
  case "$name" in
    retro)
      jq -e --arg role retro '
        any(.attempts[]; .definition.role == $role and .report.id != null and any(.launches[]; .ended_at != null))
        and any(.pull_requests[]; .protected and .state == "merged")
        and any(.plan.tasks[]; (.fixes_defect // "") != "" or ((.text // "") | contains("unexpected-health-label")))
      ' <<<"$snapshot" >/dev/null
      ;;
    passing-merger)
      forward_judge_passing_received "$snapshot"
      ;;
    required-check-refusal)
      jq -e 'any(.attempts[]; .definition.role == "merger" and .report.verdict == "fail")
        and any(.attempts[]; (.previous_attempt // "") != "" and .fix_check == "fixture-gate")' <<<"$snapshot" >/dev/null
      ;;
  esac
}

forward_judge_case() {
  local name=$1 snapshot pull head status=0
  run_dir=$evidence/runs/$name
  issue=$(jq -er .issue "$run_dir/manifest.json") || return
  if [ "$name" = passing-merger ]; then
    forward_judge_input plan-md "$work/$name/plan.md" >"$run_dir/initial-plan.json" || return
    forward_judge_input verification-md "$work/$name/verification.md" >"$run_dir/initial-verification.json" || return
  fi
  runner start >/dev/null || return
  if [ -z "$proof_case" ] && [ "$name" != passing-merger ]; then
    (until_true 600 "$name to publish its disposable pull request" forward_judge_open_pull >/dev/null) || return
    forward_judge_approve_fixture || return
  fi
  if [ "$name" = required-check-refusal ]; then
    (until_true 600 "$name to publish its disposable pull request" forward_judge_open_pull >/dev/null) || return
    pull=$(forward_judge_open_pull) || return
    head=$(jq -er '.head | select(test("^[a-f0-9]{40}$"))' <<<"$pull") || return
    (until_true 600 "merger to start on the expected head before Dispatch's CI check applies" forward_judge_merger_running "$head") || return
    dispatch_get_v2 "issues/$issue/workflow" >"$run_dir/merger-before-required-check.json" || return
    runner update-verification --verification-file "$work/$name/verification-with-gate.md" \
      >"$run_dir/add-required-check.json" || return
  fi
  (
    until_true 900 "$name terminal Dispatch and GitHub records" forward_judge_received "$name"
  ) || status=$?
  role_evidence_capture end || return
  snapshot=$run_dir/snapshots/end
  if [ "$name" = passing-merger ]; then
    cp -- "$run_dir/initial-plan.json" "$run_dir/initial-verification.json" "$snapshot/" || return
    forward_judge_dispatch_default >"$snapshot/dispatch-default-branch.json" || return
    forward_judge_plan_records "$snapshot" >"$snapshot/plan-records.jsonl" || return
  fi
  python3 -B "$root/scripts/e2e/lib/forward-judge-evidence.py" case "$name" "$snapshot" --base-branch "${proof_base:-}" || return
  return "$status"
}

run_forward_judge() {
  local name subject status=0
  local -a cases=(retro passing-merger required-check-refusal)
  [ -z "$proof_case" ] || cases=("$proof_case")
  subject=$(git -C "$source_root" rev-parse HEAD) || return
  for name in "${cases[@]}"; do forward_judge_create "$name" || return; done
  for name in "${cases[@]}"; do
    if ! forward_judge_case "$name"; then
      printf '%s\n' "The driver did not reach the terminal observation for $name." >"$run_dir/forward-judge-error.txt"
      status=1
    fi
    runner cleanup --abort >"$run_dir/cleanup.json" 2>"$run_dir/cleanup.err" || status=1
  done
  python3 -B "$root/scripts/e2e/lib/forward-judge-evidence.py" summarize "$subject" "$evidence" "$proof_case" >/dev/null || status=1
  return "$status"
}
