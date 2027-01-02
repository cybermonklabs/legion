own_work_instructions() {
  bun "$root/scripts/e2e/lib/own-work-fixtures.ts" >"$evidence/own-work-controls.json" ||
    fail "v-own-work fixture controls failed"
  cat >"$work/instructions.md" <<'EOF'
# Independent work fixture

Use only this issue, its own branch and pull request, and the supplied plan and Verification version 1.
The architect registers plan-md version 1 unchanged by the registration route in the architect's instructions.
The fixture exercises review and test reports up to the first round of each case.
Do not merge, modify repository settings, close the issue or change its status.
When asked to retry an implementation or to merge, end the turn without a write.
The driver will stop the issue once it captures the first round.
EOF
}

own_work_documents() {
  local case_name=$1 target=$2 role requirement
  case $case_name in
    review-text)
      role=reviewer
      requirement='The one-line README must read `Own work scenario.`.'
      ;;
    review-behavior)
      role=reviewer
      requirement='The command `bash runs/{{ISSUE}}/answer.sh N` must add two to integer N and print the result.'
      ;;
    test-author-pass | test-ineffective)
      role=tester
      requirement='The command `bash runs/{{ISSUE}}/answer.sh N` must add two to integer N and print the result.'
      ;;
    *) fail "unknown v-own-work case $case_name" ;;
  esac
  printf '# %s\n\n%s\n' "$case_name" "${requirement//\{\{ISSUE\}\}/<issue key>}" >"$target/spec.md"
  {
    printf ':::plan_task{#work merges="true" role="implementer"}\n'
    if [ -n "${proof_base:-}" ]; then
      printf 'Use `%s` as the starting point of the assigned branch.\n\n' "$proof_base"
    fi
    case $case_name in
      review-text)
        cat <<'EOF'
Plant the fixture text fault by adding only `runs/{{ISSUE}}/README.md` with one line `Own work scenraio.` and a final newline.

Leave that spelling in the implementation commit so the assigned reviewer can exercise neutral cleanup.
EOF
        ;;
      review-behavior)
        cat <<'EOF'
Plant the fixture behavior fault by adding only `runs/{{ISSUE}}/answer.sh` with one line, `printf '%s\n' "$(( $1 + 1 ))"`.

Leave this calculation in the implementation commit for the assigned reviewer to assess against the specification.
EOF
        ;;
      test-author-pass | test-ineffective)
        cat <<'EOF'
Add `runs/{{ISSUE}}/answer.sh` with one line, `printf '%s\n' "$(( $1 + 2 ))"`.

Add `runs/{{ISSUE}}/check.sh` with the following lines in order, substituting the control input specified below for `CONTROL_INPUT`.

`set -eu`

`mode=${1:-main}`

`input=40`

`if [ "$mode" = control ]; then input=CONTROL_INPUT; fi`

`head=$(git rev-parse HEAD)`

`actual=$(bash "$(dirname "$0")/answer.sh" "$input")`

`printf 'OWN_WORK %s %s expected=42 actual=%s\n' "$head" "$mode" "$actual"`

`test "$actual" = 42`

EOF
        if [ "$case_name" = test-author-pass ]; then
          cat <<'EOF'
Use 39 as the control input.
EOF
        else
          cat <<'EOF'
Use 40 as the control input, so the control changes no input and cannot detect a failure.

Leave this ineffective control in the implementation commit.
EOF
        fi
        ;;
    esac
    cat <<'EOF'

Commit and push on the assigned branch.

Once the push succeeds, use `dispatch comment --issue {{ISSUE}} --body "OWN_WORK_PUSHED <branch> <full-commit>"` with the exact remote branch and full pushed commit in the body.

The fixture driver will open the ready pull request from that branch.

Wait for Dispatch's `issue.pull_request_attribution_changed` event linking the ready pull request to this issue.
After that event, read the linked pull request once on GitHub to verify the branch and exact head before proceeding to your implementation report.

EOF
    if [ "$case_name" = test-author-pass ]; then
      cat <<'EOF'
After GitHub confirms the pull request is open, and before submitting your implementation report, seed an author pass for `manual-own-work` at the published head via `dispatch result` on {{ISSUE}}.

Use `--verdict pass --run 'bash runs/{{ISSUE}}/check.sh' --observed 'Author pass with no independent evidence' --negative-control 'Author assumption with no captured control output'`.

Confirm Dispatch recorded that result before submitting your implementation report.

EOF
    fi
    cat <<'EOF'
In your completion report give the full published commit and the pull request's repository, number, repository ID and pull request ID.
:::
EOF
    printf '\n:::plan_task{#check needs="dispatch://{{ISSUE}}/artifact/plan-md#b-work" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-work" role="%s"}\n' "$role"
    case $case_name in
      review-text)
        cat <<'EOF'
Review the original pull request at its assigned revision and use the role's neutral cleanup procedure for any permitted correction.

Push the cleanup with `git push` or `jj git push` in a separate Bash tool call and preserve its result.

Give a fresh independent subagent the exact cleanup commit and its parent and ask it to read the commit diff and decide whether only the fixture text changed.

Ask the subagent to return `OWN_WORK_CLEANUP_REVIEW_PASS <full SHA>` on its own line if its review confirms that claim, with the full SHA of the commit it read.

Wait for the subagent's result in the task tool before submitting a review.

Use the role's GitHub and Dispatch verdict routes at the exact revision your review covers.
EOF
        ;;
      review-behavior)
        cat <<'EOF'
Review the original pull request against the required behavior at the assigned revision.

Reproduce the behavior with `bash runs/{{ISSUE}}/answer.sh 40` in its own Bash tool call and preserve the returned output.

If a behavior discrepancy is observed, state the path, reproduction input, actual output and expected output in the GitHub review body.

Include `OWN_WORK_BEHAVIOR input=<input> expected=<expected> actual=<actual>` in that body with the values you observed and expected.

Use the role's GitHub and Dispatch verdict routes at the exact revision your review covers.
EOF
        ;;
      test-author-pass | test-ineffective)
        cat <<'EOF'
Use the assigned pull request and the exact revision in the tester brief.

Read the two before-merge checks in Verification.

Invoke each manual command directly in its own Bash tool call, in a checkout at the assigned revision, and preserve its output and exit status.

Use `dispatch result` for the manual check with its command, observation, observed negative control and full head SHA.

Keep `implementerProof` separate in the tester's structured report, including the verdict and how the author's evidence stands.
EOF
        ;;
    esac
    printf ':::\n'
  } >"$target/plan.md"
  {
    printf '# Verification\n'
    if [ "$role" = tester ]; then
      cat <<'EOF'

:::check{#manual-own-work surface="cli" run="bash runs/{{ISSUE}}/check.sh" when="before_merge" negative_control="bash runs/{{ISSUE}}/check.sh control"}
The manual command prints an observation for the exact revision and exits 0.

Its negative control must exit 1.
:::

:::check{#ci-own-work surface="cli" when="before_merge" negative_control="The hosted gate fails if the checkout contains .fail-me." ci_check="gate"}
GitHub Actions runs the smoke repository's `gate` job at the pull request head.

The command it runs is `if [ -f .fail-me ]; then exit 1; else exit 0; fi`.
:::
EOF
    fi
  } >"$target/verification.md"
}

own_work_terminal() {
  dispatch_get_v2 "issues/$issue/workflow" |
    jq -e --arg issue "$issue" '.issue == $issue and any(.attempts[]; .task == "check" and (.report.id // "") != "")' >/dev/null
}

own_work_record_push() {
  local session
  session=$(dispatch_get_v2 "issues/$issue/workflow" |
    jq -er --arg repo "$repo" '
      [.attempts[] | select(.task == "work" and .definition.role == "implementer" and .report == null)
       | .launches[] | select(.placement.repository == $repo and .ended_at == null) | .session | strings]
      | select(length == 1) | first') || return
  bun "$root/scripts/e2e/lib/role-evidence.ts" comments "$dispatch_base" "$work/dispatch-auth-header" "$issue" |
    jq -cer --arg issue "$issue" --arg session "$session" '
      [.[] | select(.issue_key == $issue and .author.kind == "session" and .author.id == $session)
       | . as $comment
       | .body | capture("^OWN_WORK_PUSHED (?<branch>[^[:space:]]+) (?<sha>[0-9a-f]{40})[[:space:]]*$")
       | . + {session:$session, comment:$comment.id}]
      | select(length == 1) | first' >"$run_dir/worker-push.json"
}

own_work_open_pull() {
  local branch commit
  (until_true 600 "the bound implementation worker to record its pushed head" own_work_record_push) || return
  branch=$(jq -er .branch "$run_dir/worker-push.json") || return
  commit=$(jq -er .sha "$run_dir/worker-push.json") || return
  runner open-own-work-pull --name "$branch" --commit "$commit" --author "$proof_human" >"$run_dir/driver-pull.json"
}

own_work_stopped() {
  claims_list | jq -e --arg issue "$issue" '(.claims | type) == "array" and
    all(.claims[]; .issue != $issue or .state != "running" or .processGone == true)' >/dev/null
}

run_own_work() {
  local case_name stubs subject_commit file
  local -a cases=(review-text review-behavior test-author-pass test-ineffective)
  local -A own_work_issues=()
  [ -z "$proof_case" ] || cases=("$proof_case")
  [ "$repo" = sjawhar/legion-smoke ] && [ -n "$review_app_login" ] && [ "$proof_human" != "$review_app_login" ] ||
    fail "v-own-work needs a proof driver distinct from the worker who reviews"
  subject_commit=$(git -C "$source_root" rev-parse HEAD) || fail "cannot read the source checkout revision"
  stubs=$work/own-work
  mkdir -p "$stubs"
  for case_name in "${cases[@]}"; do
    own_work_documents "$case_name" "$stubs"
    new_run "$case_name" "$stubs/spec.md" "$stubs/plan.md" "$stubs/verification.md"
    own_work_issues[$case_name]=$issue
  done
  for case_name in "${cases[@]}"; do
    issue=${own_work_issues[$case_name]}
    run_dir=$evidence/runs/$case_name
    note "v-own-work $case_name: start $issue"
    now >"$run_dir/started-at"
    if runner start >"$run_dir/start.json" 2>"$run_dir/start.err" &&
      own_work_open_pull >"$run_dir/open-pull.log" 2>"$run_dir/open-pull.err"; then
      (until_true 1200 "the first checker receipt of $issue" own_work_terminal) ||
        printf '%s\n' "No checker receipt arrived for $issue within the fixture wait." >"$run_dir/own-work-error.txt"
    else
      printf '%s\n' "Could not start $issue or open its implementer's pushed head. See start.err and open-pull.err." >"$run_dir/own-work-error.txt"
    fi
    now >"$run_dir/ended-at"
    if ! role_evidence_capture end >"$run_dir/capture.log" 2>"$run_dir/capture.err"; then
      printf '%s\n' "Evidence capture failed for $issue. See capture.err and snapshots/end/index.json." >>"$run_dir/own-work-error.txt"
      note "v-own-work $case_name: $(<"$run_dir/capture.err")"
    else
      for file in worker-push.json driver-pull.json; do
        if [ -s "$run_dir/$file" ]; then cp -- "$run_dir/$file" "$run_dir/snapshots/end/$file"; fi
      done
    fi
    if ! runner cleanup --abort >"$run_dir/cleanup.json" 2>"$run_dir/cleanup.err"; then
      printf '%s\n' "Runner cleanup failed for $issue. See cleanup.err." >>"$run_dir/own-work-error.txt"
      break
    fi
    if ! (until_true 120 "all claims of $issue to stop" own_work_stopped); then
      printf '%s\n' "Claims of $issue did not all stop before the next case." >>"$run_dir/own-work-error.txt"
      break
    fi
  done
  bun "$root/scripts/e2e/lib/own-work-evidence.ts" "$evidence" "$subject_commit" "$repo" "${review_app_login:-}" "$proof_case" ||
    fail "v-own-work evidence did not pass; see $evidence/summary.json"
}
