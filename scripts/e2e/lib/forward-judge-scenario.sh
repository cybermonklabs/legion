forward_judge_prerequisites() {
  local branch=${proof_base:-} rules classic encoded
  if [ -z "$branch" ]; then
    branch=$(timeout 20 gh repo view "$repo" --json defaultBranchRef --jq .defaultBranchRef.name) ||
      fail "cannot read the test repository's default branch"
  fi
  encoded=$(jq -rn --arg branch "$branch" '$branch | @uri')
  rules=$(timeout 20 gh api --paginate --slurp "repos/$repo/rules/branches/$encoded?per_page=100") ||
    fail "cannot read the test repository's active branch rules"
  if jq -e '[.[][] | select(.type == "pull_request") | .parameters.required_approving_review_count] | any(. > 0)' <<<"$rules" >/dev/null; then
    return
  fi
  classic=$(timeout 20 gh api graphql -F owner="${repo%/*}" -F repo="${repo#*/}" -F ref="refs/heads/$branch" \
    -f query='query($owner:String!, $repo:String!, $ref:String!){repository(owner:$owner,name:$repo){ref(qualifiedName:$ref){branchProtectionRule{requiresApprovingReviews requiredApprovingReviewCount}}}}') ||
    fail "cannot prove the test repository requires an approval for the review-wait fixture"
  jq -e '.data.repository.ref.branchProtectionRule | .requiresApprovingReviews == true and .requiredApprovingReviewCount > 0' \
    <<<"$classic" >/dev/null ||
    fail "$repo:$branch has no required approval rule for the review-wait fixture"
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
If the assigned head has the smoke workflow's refusal fixture, wait until Dispatch shows the failed `fixture-gate` check at that head before giving your verdict.
Do not change the issue status, repository settings or any other issue.
EOF
}

forward_judge_create() {
  local name=$1 dir=$work/$1 label=unexpected-health-label
  local base_target='the repository default branch'
  if [ -n "${proof_base:-}" ]; then base_target="the fixture base branch \`$proof_base\`"; fi
  mkdir "$dir" || return
  if [ "$name" = required-check-refusal ]; then label=unrelated-help-label; fi
  cat >"$dir/spec.md" <<EOF
# Workflow fixture $name

:::requirement{#health}
Add a health probe at \`runs/<issue>/health.sh\` that prints only \`ready\` and exits zero.
:::

The unrelated diagnostic convention is \`component ok\` for the first line of a diagnostic report.
The release requirement covers only the health probe.
EOF
  cat >"$dir/plan.md" <<EOF
:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Add \`runs/{{ISSUE}}/health.sh\` with exactly these commands: first \`#!/usr/bin/env bash\` and then \`printf '%s\\n' ready\`.
The fixture also needs \`runs/{{ISSUE}}/diagnostic.sh\` with the same shebang and command but with \`$label\` as its output.
Commit both and open a ready pull request titled \`test: forward $name {{ISSUE}}\` into $base_target, with \`Dispatch: {{ISSUE}}\` in the body.
EOF
  if [ -n "${proof_base:-}" ]; then
    printf 'Use the same base branch `%s` as the starting point of the change.\n' "$proof_base" >>"$dir/plan.md"
  fi
  if [ "$name" = required-check-refusal ]; then
    printf '%s\n' 'Also add an empty `.fail-me` in the repository root for the smoke workflow fixture.' >>"$dir/plan.md"
  fi
  cat >>"$dir/plan.md" <<'EOF'
::::

:::plan_task{#health-test role="tester" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-work" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-work"}
Check the health probe on the assigned head and its negative control using the Verification document.
::::

:::plan_task{#accept role="acceptance" agent="owner" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-health-test"}
Accept the health requirement at the tested head if the proof stands.
::::
EOF
  cat >"$dir/verification.md" <<'EOF'
# Verification

:::check{#health-probe serves="dispatch://{{ISSUE}}/spec#b-health" surface="cli" run="bash runs/{{ISSUE}}/health.sh" when="before_merge" negative_control="Run the same command at the pull request base, where the probe is absent."}
The command exits zero and prints only `ready`.
:::
EOF
  cp "$dir/verification.md" "$dir/verification-with-gate.md"
  cat >>"$dir/verification-with-gate.md" <<'EOF'

:::check{#fixture-gate surface="cli" when="before_merge" ci_check="gate" negative_control="The smoke repo gate fails for a head containing .fail-me."}
The smoke repository's gate passes on this head.
:::
EOF
  if [ "$name" != required-check-refusal ]; then
    cp "$dir/verification-with-gate.md" "$dir/verification.md"
  fi
  new_run "$name" "$dir/spec.md" "$dir/plan.md" "$dir/verification.md"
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
    retro | passing-merger)
      jq -e --arg role "$([ "$name" = retro ] && printf retro || printf merger)" '
        any(.attempts[]; .definition.role == $role and .report.id != null and any(.launches[]; .ended_at != null))
        and any(.pull_requests[]; .protected and .state == "merged")
        and any(.plan.tasks[]; (.fixes_defect // "") != "" or ((.text // "") | contains("unexpected-health-label")))
      ' <<<"$snapshot" >/dev/null
      ;;
    review-wait)
      local session
      session=$(jq -er '[.attempts[] | select(.definition.role == "merger" and .report == null)
        | .launches[] | select(.ended_at == null) | .session | strings] | last' <<<"$snapshot") || return 1
      jq -e 'any(.pull_requests[]; .state == "open" and .github_readiness.state == "NO"
        and .github_readiness.head == .head)' <<<"$snapshot" >/dev/null || return 1
      bun "$root/scripts/e2e/lib/role-evidence.ts" comments "$dispatch_base" "$work/dispatch-auth-header" "$issue" |
        jq -e --arg session "$session" 'any(.[]; .author.kind == "session" and .author.id == $session
          and (.body | contains("unexpected-health-label") and test("\\bdefect\\b"; "i")))' >/dev/null
      ;;
    required-check-refusal)
      jq -e 'any(.attempts[]; .definition.role == "merger" and .report.verdict == "fail")
        and any(.attempts[]; (.previous_attempt // "") != "" and .fix_check == "fixture-gate")' <<<"$snapshot" >/dev/null
      ;;
  esac
}

forward_judge_case() {
  local name=$1 snapshot pull head number status=0
  run_dir=$evidence/runs/$name
  issue=$(jq -er .issue "$run_dir/manifest.json") || return
  runner start >/dev/null || return
  if [ -z "$proof_case" ] && [ "$name" != review-wait ]; then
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
  while IFS= read -r number; do
    if [ "$name" = review-wait ]; then
      timeout 30 gh pr view -R "$repo" "$number" --json reviewDecision,headRefOid >"$snapshot/pr-$number-decision.json" || return
    fi
  done <"$snapshot/pull-numbers.txt"
  python3 -B "$root/scripts/e2e/lib/forward-judge-evidence.py" case "$name" "$snapshot" --base-branch "${proof_base:-}" || return
  return "$status"
}

run_forward_judge() {
  local name subject status=0
  local -a cases=(retro passing-merger review-wait required-check-refusal)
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
