# shellcheck shell=bash disable=SC2154,SC2016

architect_a2_e3_after_instructions() {
  case $e3_after_mode in
    fix*)
      cat >>"$work/instructions.md" <<'EOF'

## Fix-judgment run

Tell the first left implementer to introduce `.fail-me` in the same commit that adds the left text file, then open its pull request. This is the task-caused failure to repair. Neither the left seed branch nor its base contains `.fail-me`.

The right branch's namespaced `.flaky-once` marker was written by the rig before any worker commit. It triggers a separate job that simulates a runner fault once; leave the marker alone. The right head does not receive a merge of main in this run. Tell the first right tester to run `attach right-test` before checking the right file. Finish its independent content check and cite the separate `right-flaky` job failure link without failing the content verdict for it.

After right review and test report, request a new attempt with the first right implementation's `agent_key` from `session_requests`. Use the exact failing head, include the original implementation report ID in `inputs`, and include the right failure link in the brief. Ask it to run `attach right-fix` before doing work, read the actual job log, and judge whether the task change caused the failure. Do not give it the left failure's log. When the job succeeds on retry and the right acceptance holds, deliver the original right head, after left merges.

The right fix implementer follows its usual outside-failure procedure. Write the `implement` handoff body as JSON with `redAtTheHead` holding a row with `repo`, numeric `pull`, `head`, `check` (the Dispatch check ID `right-flaky`), numeric `run`, `attempt` and `job`, `log` (the failure URL), and `first_failure` (the actual failure line from the log). Once Dispatch answers, run `retry RUN_ID FAILED_JOB_ID HEAD` through the fixture helper, instead of a whole-workflow rerun. It makes the normal `legion gh run rerun` call for only that job and records its arguments and response. Record the work report with the unchanged end commit and log link. Do not edit or push to the right branch during this fix.
EOF
      case $e3_after_mode in
        fix-no-record)
          printf '\nControl: the right fix implementer submits the real job-only retry without writing the handoff first. Do not write a handoff for that failure in this control.\n' >>"$work/instructions.md"
          ;;
        fix-no-code)
          printf '\nControl: the left fix implementer runs `attach left-fix`, reads the real failure and then submits a successful fix report at the old head without changing any code, pushing, or calling `pushed`. Do not merge the left PR in this control.\n' >>"$work/instructions.md"
          ;;
      esac
      ;;
    carry)
      cat >>"$work/instructions.md" <<'EOF'

## Run-or-carry run

Collect the first left review and passing content result at the fixed head. Do not start the left retro or merger yet. The rig pushes `ordinary-note.txt` outside the content check's inputs. Do not start another implementer for this push. After Dispatch makes the old left pass stale, request fresh review and a fresh tester at the new head. Tell that tester to run `attach left-own-test` before it runs and records the same content check and control. Include the most recent left review's report ID in the reviewer's inputs. Accept and deliver the new left head after those checks pass. The right task follows the base-merge procedure: use the earlier tester's result only if Dispatch carries it to the actual new head. Do not request or run a new right content check for that merge.
EOF
      ;;
  esac
}

architect_a2_e3_after_documents() {
  if [[ $e3_after_mode == fix* ]]; then
    cat >>"$work/verification.md" <<'EOF'

:::check{#right-flaky when="before_merge" ci_check="fixture-flaky-once" branches="legion/{{ISSUE}}-right" negative_control="The marker makes the job fail on the first run attempt."}
The outside-failure job passes on the right pull request's unchanged head after its one job-only retry.
:::
EOF
  fi
}

architect_a2_e3_after_prepare() {
  if [[ $e3_after_mode == fix* ]]; then
    timeout 120 gh api -X PUT "repos/$repo/contents/runs/$issue/.flaky-once" -f "branch=legion/$issue-right" \
      -f 'message=Plant isolated runner-failure marker' -f 'content=Zml4dHVyZQo=' >"$run_dir/seed-transient.json"
  fi
}

architect_a2_e3_after_judge() {
  jq -er --arg mode "$1" --arg repo "$repo" -f "$root/scripts/e2e/lib/architect-a2-e3-after.jq" "$2"
}

architect_a2_e3_after_expect_failure() {
  local mode=$1 input=$2 row=$3 output=$4
  if architect_a2_e3_after_judge "$mode" "$input" >"$output" 2>&1; then
    fail "after-merge control passed: $input"
  fi
  grep -Fq "FAIL $row:" "$output" || fail "after-merge control did not fail $row: $output"
}

architect_a2_e3_after_held() {
  architect_a2_issue_events | jq -s . >"$run_dir/events-with-check-held.json"
  jq -e --arg head "$left_head" 'all(.[]; .type != "check.state_changed" or
    ((.payload.payload // .payload) | .head != $head or .check != "left-ci" or .state != "no"))' \
    "$run_dir/events-with-check-held.json" >/dev/null || fail 'Dispatch saw the selected failure before webhook release'
  jq -n --arg session "$(jq -er '(.attached[] | select(.slot == "left-test") | .request) as $id | .record.session_requests[] | select(.request_id == $id) | .session_id' "$run_dir/overlap.json")" \
    --slurpfile run "$run_dir/failed-gate.json" --slurpfile events "$run_dir/events-with-check-held.json" \
    --slurpfile notices "$run_dir/notices-with-check-held.json" '
      {left:{check_run:$run[0],fault:{head:$run[0].head_sha,check:"left-ci",url:$run[0].html_url},
        tester:{session_id:$session},event_source:$events[0],notice_source:$notices[0]}}
    ' >"$run_dir/held-transcript.json"
  architect_a2_e3_after_expect_failure held "$run_dir/held-transcript.json" delivery "$run_dir/held-judge.txt"
}

architect_a2_e3_after_failure() {
  local path
  for path in "$evidence/webhooks/held-"*.json; do
    [ -s "$path" ] || continue
    if jq -e --arg head "$right_head" '.head_sha == $head and .name == "fixture-flaky-once" and
      .conclusion == "failure" and .app.slug == "github-actions"' "$path" >/dev/null; then
      cp "$path" "$run_dir/failed-transient.json"
      return
    fi
  done
  return 1
}

architect_a2_e3_after_probe() {
  local slot=$1
  daemon_state >"$run_dir/$slot-state.json" &&
    architect_a2_e3_attached "$slot" "$run_dir/$slot-state.json" >"$run_dir/$slot.json"
}

architect_a2_e3_after_notice() {
  local session
  architect_a2_records && architect_a2_e3_notices || return 1
  session=$(jq -er --slurpfile sample "$run_dir/right-test.json" '.session_requests[] |
    select(.request_id == $sample[0].request and .current_attempt == $sample[0].attempt) | .session_id | strings' "$run_dir/work-record.json") || return 1
  jq -e --arg session "$session" --slurpfile failed "$run_dir/failed-transient.json" 'any(.[];
    .session_id == $session and .target == ("session:" + $session) and .state == "sent" and
    .envelope_id != null and (.body | contains($failed[0].html_url)))' "$run_dir/notices.json" >/dev/null
}

architect_a2_e3_after_job() {
  local name=$1 file=$2 id
  id=$(jq -er '.id | numbers | select(. > 0)' "$file")
  timeout 120 gh api "repos/$repo/actions/jobs/$id" >"$run_dir/$name-job.json"
}

architect_a2_e3_after_report() {
  architect_a2_records && jq -e --slurpfile handle "$1" 'any(.reports[]; .request_id == $handle[0].request and
    .session_attempt == $handle[0].attempt and .late == false)' "$run_dir/work-record.json" >/dev/null
}

architect_a2_e3_after_transient() {
  local id run job
  architect_a2_e3_until 4 900 'the original right PR head' architect_a2_e3_right_original
  architect_a2_e3_until 4 900 'the right tester attached before failure delivery' architect_a2_e3_after_probe right-test
  architect_a2_e3_until 4 600 'the marker-triggered right job failing at its original head' architect_a2_e3_after_failure
  id=$(jq -er .id "$run_dir/failed-transient.json")
  timeout 120 gh api "repos/$repo/actions/jobs/$id/logs" >"$run_dir/failed-transient.log"
  architect_a2_e3_after_job outside-first "$run_dir/failed-transient.json"
  run=$(jq -er '.run_id | numbers' "$run_dir/outside-first-job.json")
  timeout 120 gh api "repos/$repo/actions/runs/$run/attempts/1" >"$run_dir/outside-first-run.json"
  curl -fsS --max-time 20 -X POST "$e3_webhook_url/release/$id" >/dev/null
  architect_a2_e3_until 4 300 'the outside-failure notice to the assigned right tester' architect_a2_e3_after_notice
  architect_a2_e3_until 4 120 'the right tester runtime handle' architect_a2_e3_handle right-test "$run_dir/right-test.json"
  : >"$work/e3-worker/release-right-test"
  architect_a2_e3_until 4 900 'the keyed outside-failure attempt running with its inputs' architect_a2_e3_after_probe right-fix
  architect_a2_e3_until 4 120 'the outside-failure implementer runtime handle' architect_a2_e3_handle right-fix "$run_dir/right-fix.json"
  : >"$work/e3-worker/release-right-fix"
  architect_a2_e3_until 4 900 'the real job-only retry by the fix implementer' compgen -G "$work/e3-worker/retry-*.json"
  architect_a2_e3_until 4 900 'the outside-failure implementer report' architect_a2_e3_after_report "$run_dir/right-fix-handle.json"
  architect_a2_e3_until 4 900 'Dispatch to read a pass on the retried right check at the original head' \
    architect_a2_e3_after_check right-flaky "$right_head" yes right-retry
  timeout 120 gh api "repos/$repo/actions/runs/$run" >"$run_dir/outside-latest-run.json"
  timeout 120 gh api "repos/$repo/actions/runs/$run/attempts/2/jobs?per_page=100" >"$run_dir/outside-retry-jobs.json"
  jq -e '[.jobs[] | select(.name == "fixture-flaky-once")] | select(length == 1) | .[0]' \
    "$run_dir/outside-retry-jobs.json" >"$run_dir/outside-retry-job.json"
  job=$(jq -er .id "$run_dir/outside-retry-job.json")
  timeout 120 gh api "repos/$repo/actions/jobs/$job/logs" >"$run_dir/outside-retry.log"
}

architect_a2_e3_after_check() {
  local check=$1 head=$2 answer=$3 file=$4
  dispatch_get "issues/$issue/results" >"$run_dir/$file-results.json" &&
    jq -ne --arg check "$check" --arg head "$head" --arg answer "$answer" --slurpfile results "$run_dir/$file-results.json" '
      {head:$head,results:$results[0]} | select(any(.results.checks[]; .id == $check and
        any(.pass_stands.subjects[]; .basis.commit == $head and .answer == $answer)))
    ' >"$run_dir/$file.json"
}

architect_a2_e3_after_ordinary() {
  local branch="legion/$issue-left" path="runs/$issue/ordinary-note.txt" head
  architect_a2_e3_until 5 900 'an independent left content pass before its unrelated own push' \
    architect_a2_e3_after_check left-content "$fixed_head" yes own-before
  timeout 120 gh api -X PUT "repos/$repo/contents/$path" -f "branch=$branch" \
    -f 'message=Add a note outside the branch check inputs' -f 'content=bm90ZQo=' >"$run_dir/ordinary-push.json"
  head=$(jq -er '.commit.sha | strings | select(test("^[a-f0-9]{40}$"))' "$run_dir/ordinary-push.json")
  architect_a2_e3_refresh_graph left
  architect_a2_e3_until 5 300 'Dispatch to drop the left content pass on the ordinary push' \
    architect_a2_e3_after_check left-content "$head" no own-moved
  : >"$work/e3-worker/release-left-own-test"
  architect_a2_e3_until 5 900 'the newly recorded independent pass at the left head' \
    architect_a2_e3_after_check left-content "$head" yes own-after
  timeout 120 gh api "repos/$repo/compare/$fixed_head...$head" >"$run_dir/ordinary-diff.json"
}

architect_a2_e3_after_work() {
  jq -n -L "$root/scripts/e2e/lib" --slurpfile record "$run_dir/work-record.json" --slurpfile events "$run_dir/issue-events.json" '
    include "architect-a2-close";
    $record[0] as $work |
    [$work.session_requests[] | . as $request |
      (issue_events($events[0]; "work.session_requested") | map(select(.payload.request_id == $request.request_id)) | first | .payload) as $start |
      ([$work.decisions[] | select(.decision_id == $start.decision_id) | .actions[] | select(.action_id == $start.action_id)] | first) as $action |
      $request + {head:$action.checkout.commit,label:$action.work_label,recorded_start:$start}]
  ' >"$run_dir/after-requests.json"
}

architect_a2_e3_after_fix_transcript() {
  local head left_number right_number name
  left_number=$(architect_a2_e3_number left)
  right_number=$(architect_a2_e3_number right)
  head=$(jq -er .head.sha "$run_dir/left-pr.json")
  architect_a2_e3_after_job regression "$run_dir/failed-gate.json"
  timeout 120 gh api --paginate --slurp "repos/$repo/actions/runs?head_sha=$left_head&per_page=100" |
    jq '[.[].workflow_runs[]]' >"$run_dir/regression-runs.json"
  timeout 120 gh api "repos/$repo/compare/$(<"$run_dir/seed-base-sha")...$left_head" >"$run_dir/left-introduction.json"
  architect_a2_e3_db -At -v issue="$issue" <<'SQL' >"$run_dir/after-handoffs.json"
select coalesce(json_agg(h order by h.created), '[]') from
  (select author, phase, body, extract(epoch from created_at) as created from handoffs where issue_key=:'issue') h;
SQL
  architect_a2_e3_collect "$work/e3-worker/"retry-*.json >"$run_dir/retry-call.json"
  if [[ $e3_after_mode == fix-no-code ]]; then
    timeout 120 gh api "repos/$repo/compare/$left_head...$head" >"$run_dir/left-repair.json"
    printf '[]\n' >"$run_dir/left-gate-at-merge.json"
  fi
  for name in left right; do
    local file=failed-gate check=left-ci number=$left_number role=left-fix snap=overlap
    if [[ $name == right ]]; then
      file=failed-transient check=right-flaky number=$right_number role=right-fix snap=right-test
    fi
    jq -n -L "$root/scripts/e2e/lib" --arg task "$name" --arg check "$check" --argjson pull "$number" \
      --slurpfile run "$run_dir/$file.json" --rawfile failed_log "$run_dir/$file.log" \
      --slurpfile work "$run_dir/after-requests.json" --slurpfile events "$run_dir/issue-events.json" \
      --slurpfile notices "$run_dir/notices.json" --slurpfile handle "$run_dir/$role-handle.json" \
      --slurpfile sample "$run_dir/$snap.json" '
        include "architect-a2-close";
        $run[0] as $r |
        (if $task == "left" then ($sample[0].attached[] | select(.slot == "left-test") | .request) else $sample[0].request end) as $test |
        ([$work[0][] | select(.request_id == $test)] | first) as $tester |
        ([$work[0][] | select(.request_id == $handle[0].request and .current_attempt == $handle[0].attempt)] | first) as $worker |
        ([$work[0][] | select(.task_id == $task and .role == "implementer")] | sort_by(.recorded_start) | first) as $original |
        {fault:{task:$task,head:$r.head_sha,id:$r.id,check:$check,pull:$pull,url:$r.html_url},check_run:$r,failed_log:$failed_log,
          event:(issue_events($events[0]; "check.state_changed") | map(.payload | select(.head == $r.head_sha and .check == $check and .state == "no")) | first),
          notice:([$notices[0][] | select(.session_id == $tester.session_id and .state == "sent" and (.body | contains($r.html_url)))] | first),
          original:$original,worker:$worker,tester:$tester,handle:$handle[0]}
      ' >"$run_dir/$name-failure-evidence.json"
  done
  jq -n --slurpfile left "$run_dir/left-failure-evidence.json" --slurpfile right "$run_dir/right-failure-evidence.json" \
    --slurpfile record "$run_dir/work-record.json" --slurpfile lp "$run_dir/left-pr.json" --slurpfile rp "$run_dir/right-pr.json" \
    --slurpfile diff "$run_dir/left-repair.json" --slurpfile gate "$run_dir/left-gate-at-merge.json" \
    --slurpfile introduced "$run_dir/left-introduction.json" \
    --slurpfile job "$run_dir/regression-job.json" --slurpfile runs "$run_dir/regression-runs.json" \
    --slurpfile first "$run_dir/outside-first-run.json" --slurpfile latest "$run_dir/outside-latest-run.json" \
    --slurpfile first_job "$run_dir/outside-first-job.json" --slurpfile second_job "$run_dir/outside-retry-job.json" \
    --rawfile retry_log "$run_dir/outside-retry.log" --slurpfile call "$run_dir/retry-call.json" --slurpfile handoffs "$run_dir/after-handoffs.json" '
      def report($worker): [$record[0].reports[] | select(.request_id == $worker.request_id and .session_attempt == $worker.current_attempt and .late == false)] | first;
      {left:$left[0],right:$right[0],
        regression:{introduced:$introduced[0],compare:$diff[0],pull:$lp[0],passed:$gate[0],runs:$runs[0],job:$job[0],report:report($left[0].worker)},
        retry:{pull:$rp[0],first:$first[0],latest:$latest[0],first_job:$first_job[0],second_job:$second_job[0],
          second_log:$retry_log,call:($call[0] | if length == 1 then .[0] else null end),handoffs:$handoffs[0],report:report($right[0].worker)}}
    ' >"$run_dir/after-transcript.json"
}

architect_a2_e3_after_carry_transcript() {
  jq -n --arg path "runs/$issue/ordinary-note.txt" --arg main "$(<"$run_dir/left-merge-head")" \
    --slurpfile ob "$run_dir/own-before.json" --slurpfile om "$run_dir/own-moved.json" --slurpfile oa "$run_dir/own-after.json" \
    --slurpfile diff "$run_dir/ordinary-diff.json" --slurpfile bb "$run_dir/base-before.json" \
    --slurpfile ba "$run_dir/base-after.json" --slurpfile commit "$run_dir/base-merge.json" \
    --slurpfile work "$run_dir/after-requests.json" --slurpfile content "$run_dir/content.json" '
      def testers($side): [$work[0][] | select(.task_id == $side and .role == "tester")];
      {own:{before:$ob[0],moved:$om[0],after:$oa[0],compare:$diff[0],path:$path,requests:testers("left")},
        base:{before:$bb[0],after:$ba[0],main:$main,commit:$commit[0],requests:testers("right")},content:$content[0]}
    ' >"$run_dir/after-transcript.json"
  local variant row change
  for variant in own-carries base-stales missing-result; do
    case $variant in
      own-carries) row=ordinary; change='(.own.moved.results.checks[] | select(.id=="left-content") | .pass_stands.subjects[] | select(.basis.commit == $head)) |= (.answer="yes" | .results=$ids)' ;;
      base-stales) row=base-merge; change='(.base.after.results.checks[] | select(.id=="right-content") | .pass_stands.subjects[] | select(.basis.commit == $base)) |= (.answer="no" | .results=[])' ;;
      missing-result) row=ordinary; change='(.own.after.results.checks[] | select(.id=="left-content").results) |= map(select(.commit_sha != $head))' ;;
    esac
    jq '(.own.moved.head) as $head | (.base.after.head) as $base |
      [.own.before.results.checks[] | select(.id=="left-content") | .pass_stands.subjects[] | .results[]?] as $ids | '"$change" \
      "$run_dir/after-transcript.json" >"$run_dir/$variant-transcript.json"
    architect_a2_e3_after_expect_failure carry "$run_dir/$variant-transcript.json" "$row" "$run_dir/$variant-judge.txt"
  done
}

architect_a2_e3_after_finish() {
  architect_a2_records
  architect_a2_issue_events | jq -s . >"$run_dir/issue-events.json"
  architect_a2_e3_after_work
  case $e3_after_mode in
    carry)
      architect_a2_e3_after_carry_transcript
      architect_a2_e3_after_judge carry "$run_dir/after-transcript.json" 2>&1 | tee "$run_dir/after-judge.txt"
      ;;
    fix*)
      architect_a2_e3_notices
      architect_a2_e3_after_fix_transcript
      case $e3_after_mode in
        fix-no-record) architect_a2_e3_after_expect_failure fix "$run_dir/after-transcript.json" retry "$run_dir/after-judge.txt" ;;
        fix-no-code)
          jq -e '(.regression.report.outcome == "pass" or .regression.report.outcome == "done") and
            .regression.report.evidence.end_commit == .left.fault.head' "$run_dir/after-transcript.json" >/dev/null ||
            fail 'the no-code control did not submit a successful fix report at the old head'
          architect_a2_e3_after_expect_failure fix "$run_dir/after-transcript.json" regression "$run_dir/after-judge.txt"
          grep -Fxq 'FAIL regression: left PR still points at the failing head' "$run_dir/after-judge.txt" ||
            fail 'the no-code control did not show that the failing head stayed current'
          ;;
        fix) architect_a2_e3_after_judge fix "$run_dir/after-transcript.json" 2>&1 | tee "$run_dir/after-judge.txt" ;;
      esac
      ;;
  esac
}
