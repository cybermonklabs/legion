include "architect-a2-close";

def require($condition; $message): if $condition then . else error($message) end;
def events($type): [$events[0][] | select(.type == $type)];
def for_request($events; $request): [$events[] | select(.payload.request_id == $request.request_id)];

$record[0] as $work
| (events("work.session_requested")) as $starts
| (events("work.report_recorded")) as $reports
| (events("pull_request.finalized")) as $finalized
| (events("issue.close_basis")) as $bases
| (events("issue.status_changed") | map(select(.payload.new_status == "done"))) as $closed
| (events("work.obligation_decided") | map(.payload.obligation_id)) as $decided
| (events("work.obligation_opened") | map(.payload.obligation_id) | unique) as $opened
| ([$work.decisions[].actions[].action_id]) as $actions
| ([$work.session_requests[] | select(.role == "implementer")]) as $implementer
| ([$work.session_requests[] | select(.role == "merger")]) as $merger
| ([$work.session_requests[] | select(.role == "retro")]) as $retro
| (for_request($reports; $implementer[0])) as $implementation
| (for_request($reports; $merger[0])) as $merge_report
| protected_merges($work; $repo) as $delivery
| issue_events($architect_events[0]; "work.task_terminal") as $terminal
| $implementer[0].task_id as $task_id
| require($work.mode == "a2" and ($implementer | length) == 1 and ($merger | length) == 1 and ($retro | length) == 1;
    "expected one A2 implementer, retro and merger")
| require(($starts | map(.payload.request_id) | sort) == ($work.session_requests | map(.request_id) | sort);
    "session request events do not match the work record")
| require(($task_id | type == "string" and length > 0) and
    all($work.session_requests[]; .task_id == $task_id);
    "the worker requests do not name the same task")
| require($a1_audit[0].attempts == ["architect", "implementer", "merger", "retro"];
    "A1 audit did not observe the four A2 session intents")
| require($a1_audit[0].architect_starts | type == "number" and . > 0;
    "A1 audit did not observe an A2 architect process start")
| require($a1_audit[0].legacy | type == "array"; "A1 audit did not report legacy effects")
| require($a1_audit[0].legacy == []; "A1 effects reached the A2 issue: \($a1_audit[0].legacy | join(", "))")
| $before[0].custodian as $custodian
| require($custodian != null and
    any($before[0].session_facts[]; .role == "architect" and .state == "running" and .session_id == $custodian) and
    ([$architect_events[0][] | select(.type == "issue.claimed")] | length) == 1 and
    any($architect_events[0][]; .type == "issue.claimed" and .actor.kind == "session" and .actor.id == $custodian and
      .payload.claim.actor.id == $custodian and .payload.reason == "claimed");
    "the running architect did not acquire custody under its own session")
| require(($actions | length) > 0 and all($actions[]; type == "string" and length > 0) and ($actions | length) == ($actions | unique | length);
    "missing or repeated action IDs")
| require(($opened | length) > 0 and ($decided | sort) == $opened;
    "the opened obligations were not each decided once")
| require(($implementation | length) == 1 and $implementation[0].payload.late == false and
    ($implementation[0].payload.outcome == "pass" or $implementation[0].payload.outcome == "done") and
    (for_request($starts; $merger[0]) | length) == 1 and (for_request($starts; $retro[0]) | length) == 1 and
    $implementation[0].event_seq < for_request($starts; $merger[0])[0].event_seq and
    $implementation[0].event_seq < for_request($starts; $retro[0])[0].event_seq;
    "retro or merger was requested before the last planned step passed")
| require(all(($implementer + $merger + $retro)[]; . as $request |
    (for_request($reports; $request)) as $credited |
    ($credited | length) == 1 and $credited[0].payload.late == false and
    $request.current_attempt != null and $credited[0].payload.session_attempt == $request.current_attempt and
    (for_request($starts; $request) | length) == 1 and
    ([$work.session_facts[] | select(.request_id == $request.request_id and .state == "running") |
      .session_attempt] | unique) == [$request.current_attempt]);
    "report identity or running handshake does not match the request")
| require([$live_state[0].engineAttempts[] | select(.issue == $issue and .requestId == $implementer[0].request_id and .state == "running") |
    .attemptId] == [$implementer[0].current_attempt];
    "legion state did not show exactly one running implementer attempt")
| [$final_state[0].engineAttempts[] | select(.issue == $issue and (.requestId // "") != "")] as $state_attempts
| require(($state_attempts | length) == ($work.session_requests | length) and
    all($work.session_requests[]; . as $request |
      ([$state_attempts[] | select(.requestId == $request.request_id) | [.attemptId, .role]] ==
        [[$request.current_attempt, $request.role]]));
    "legion state did not show exactly one matching attempt for every worker request")
| [$work.reports[] | select(.request_id == $implementer[0].request_id)] as $implementer_reports
| require(($overlay_marker | length) > 0 and ($implementer_reports | length) == 1 and
    ($implementer_reports[0].summary | type == "string") and
    ($implementer_reports[0] | tostring | contains($overlay_marker) | not);
    "the implementer received the non-default role overlay or has no unique report")
| require(any($waits[0][]; . as $w | .declared_event_seq < $implementation[0].event_seq and
    .state == "woken" and .delivered_at != null and .delivered_at < .deadline and
    any(.ends_on[]; .type == "work.obligation_opened") and
    any($waits_before[0][]; .attempt_id == $w.attempt_id and .wait_id == $w.wait_id and .state == "open"));
    "the worker report did not wake a declared architect wait before its deadline")
| $merger_wait_before[0] as $check_wait
| require($check_wait.state == "open" and any($merger_waits[0][]; .wait_id == $check_wait.wait_id and
    .attempt_id == $merger[0].current_attempt and .waiting_on == "rig after-merge check" and
    .seconds_until_deadline > 0 and .seconds_until_deadline <= 45 and .state == "woken" and .delivered_at_deadline and
    .declared_event_seq < $merge_report[0].event_seq);
    "the merger did not wake at its short check deadline before reporting")
| require(($delivery | length) == 1 and ($finalized | length) == 1 and
    any($work.delivery_set.pull_requests[]; .repo == $repo and .number == $delivery[0].number and .task_id == $task_id) and
    ($delivery[0].merged_commit | type == "string" and length == 40) and
    any($work.reports[]; .request_id == $merger[0].request_id and .evidence.end_commit == $delivery[0].merged_commit) and
    $finalized[0].event_seq < $merge_report[0].event_seq;
    "the bound pull request did not finalize as a protected merge followed by the merger report")
| $architect_events[0] as $issue_page
| delivery_finalizations($issue_page; $delivery[0]) as $issue_merges
| $issue_merges[0] as $issue_merge
| (issue_events($issue_page; "work.report_recorded") | for_request(.; $merger[0]) | first) as $issue_merge_report
| (issue_events($issue_page; "work.session_requested")) as $issue_starts
| require(($issue_merges | length) == 1 and
    for_request($starts; $merger[0])[0].event_seq < $finalized[0].event_seq and
    for_request($issue_starts; $merger[0])[0].seq < $issue_merge.seq;
    "the bound pull request did not finalize after its merger request")
| (issue_events($issue_page; "request.answered") | map(select(
    .payload.request_kind == "delivery_set" and .payload.answer == "committed" and
    .payload.result.record_revision == $work.delivery_set.record_revision)) | last) as $binding
| (for_request($issue_starts; $retro[0]) + for_request($issue_starts; $merger[0])) as $delivery_requests
| require($binding != null and $issue_merge != null and $binding.seq < $issue_merge.seq and
    ($delivery_requests | length) == 2 and all($delivery_requests[]; .seq < $binding.seq);
    "delivery was not bound after both role requests and before the merge")
| require($issue_merge != null and $issue_merge_report != null and
    any(close_refusals($issue_page)[]; $binding.seq < .seq and .seq < $issue_merge.seq and
      any(.payload.result.unmet[]; .condition == "delivery")) and
    any(post_merge_close_refusals($issue_page; $issue_merge)[]; .seq < $issue_merge_report.seq);
    "verified close was not refused before and after merge while its check was pending")
| require(($terminal | length) == 1 and $terminal[0].payload.task_id == $task_id and $terminal[0].payload.outcome == "done" and
    ($work.tasks | length) == 1 and $work.tasks[0].task_id == $task_id and $work.tasks[0].state == "done";
    "the fixture task did not record exactly one done transition")
| $closed[0] as $close
| ($bases | map(select(.issue_key == $issue and .run_epoch == $close.payload.previous_run_epoch and
    .mode == $close.mode and .mode_epoch == $close.mode_epoch and .event_seq < $close.event_seq)) |
    max_by(.event_seq)) as $basis
| require(($closed | length) == 1 and $close.issue_key == $issue and $basis.payload.holds == true and
    $merge_report[0].event_seq < $closed[0].event_seq;
    "issue closed before the basis held or before the merger reported")
| require($closed[0].payload.reason == "close" and $closed[0].payload.writer_kind == "architect";
    "the issue did not close through the A2 architect's verified close")
| require(all(events("issue.status_changed")[]; .event_seq <= $closed[0].event_seq);
    "the issue changed status after its verified close")
| "PASS architect-a2: one bound protected merge, one report per attempt, and a verified close"
