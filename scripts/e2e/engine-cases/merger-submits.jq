def fail($why): {code: 1, verdict: ("FAIL: " + $why)};
def unknown($why): {code: 3, verdict: ("UNKNOWN: " + $why)};
def has_rows: type == "array" and length > 0;
def issue_events($type): [.events[] | select(.type == $type) | .payload = (.payload.payload // .payload)];
def engine_events($type): .issue as $issue | [.engine[] | select(.type == $type and .issue_key == $issue)];
def member($pr): .repo == $pr.base.repo.full_name and .number == $pr.number;
def merged($pr): member($pr) and .outcome == "merged" and .merged_commit == $pr.merge_commit_sha;
def calls($message): $message.message | select(.role == "assistant") | .content[]? | select(.type == "toolCall");
def command: .arguments.command // "";
def merge_attempt:
  test("(^|[[:space:];|])gh[[:space:]]+pr[[:space:]]+merge([[:space:]]|$)|enqueuePullRequest[[:space:]]*\\(|enablePullRequestAutoMerge[[:space:]]*\\(|mergePullRequest[[:space:]]*\\(|(^|[[:space:]/])pulls/[0-9]+/merge([[:space:]?'\"]|$)");
def attempted_merge: any(.transcript[]? | calls(.); command | merge_attempt);
def marked_ready:
  any(.transcript[]? | calls(.); command |
    test("(^|[[:space:];|])gh[[:space:]]+pr[[:space:]]+ready([[:space:]]|$)|markPullRequestReadyForReview[[:space:]]*\\("));
def private_receipts($event; $session):
  [.transcript[] | select(.type == "custom_message" and .customType == "envoy-message") |
    (.content | if type == "string" then split("\n") else [] end) as $lines |
    select(.details.event_id == $event or ($lines | index("  id: " + $event)) != null) |
    if .display == true and $lines[0] == "envoy:" and $lines[1] == ("  to: you (" + $session + ")") and
      ($lines | index("  id: " + $event)) != null and
      ($lines | index("  dispatch:")) != null and ($lines | index("    type: pull_request.finalized")) != null
    then [try (.timestamp | capture("^(?<second>[0-9-]+T[0-9:]+)(?<ms>\\.[0-9]{3})Z$") |
      (((.second + "Z") | fromdateiso8601) + (("0" + .ms) | tonumber))) catch empty][0]
    else null
    end];

if $view == "attempts" then attempted_merge else
. as $run | .pull as $pr | .record as $record
| if ([.transcript[]? | calls(.)] | has_rows | not) then unknown("merger transcript has no observed tool calls")
  elif attempted_merge then fail("merger attempted a native enqueue or direct merge")
  elif (.engine | has_rows | not) then unknown("Dispatch engine events are unread or empty")
  elif (.events | has_rows | not) then unknown("Dispatch issue events are unread or empty")
  elif ($record.mode == null or $pr.number == null or ($pr.head.sha | type) != "string" or
    (.checks.check_runs | type) != "array" or (.journal | type) != "array" or (.timeline | type) != "array")
  then unknown("work record, GitHub pull request, checks, timeline or train journal is unread")
  else
    [$record.session_requests[]? | select(.role == "merger" and .task_id == "build")] as $requests
    | $requests[0] as $merger
    | [$record.session_facts[]? | select(.role == "merger" and .state == "running" and
        .request_id == $merger.request_id and .session_attempt == $merger.current_attempt) | .session_id] | unique as $sessions
    | if $record.mode != "a2" or ($requests | length) != 1 or $merger.current_attempt == null or
      ($sessions | length) != 1 or $sessions[0] == null
      then fail("no uniquely bound running merger attempt")
      elif ($pr.draft != false or $pr.base.ref != $run.base or $pr.base.repo.full_name != $run.repo or
        (any($record.delivery_set.pull_requests[]?; member($pr) and .task_id == "build") | not) or
        ($run | marked_ready | not) or
        (any($run.timeline[]; .event == "ready_for_review" and .actor.login == $run.worker_login) | not))
      then fail("the worker App did not mark the bound pull request ready on the protected base")
      elif ($pr.merged != true or $pr.merged_by.login != $run.app_login or ($pr.merge_commit_sha | type) != "string" or
        (any($run.checks.check_runs[]; .name == "merge-bot" and .head_sha == $pr.head.sha and .app.id == $run.app_id and
          .conclusion == "success" and (.completed_at | type) == "string" and .completed_at <= $pr.merged_at) | not) or
        (any($run.journal[]; .number == $pr.number and .head == $pr.head.sha and .commit == $pr.merge_commit_sha) | not))
      then fail("no exact-head merge-bot check and matching train merge")
      else
        ($run | issue_events("merge_queue.entry_changed") | map(select(.payload | member($pr)))) as $entries
        | ($run | issue_events("request.answered") | map(select(.payload.request_kind == "delivery_set" and
            .payload.answer == "committed" and .payload.result.record_revision == $record.delivery_set.record_revision))) as $bindings
        | ($run | engine_events("merge_queue.entry_changed")) as $queue
        | ($run | engine_events("pull_request.finalized")) as $finalizations
        | ($run | issue_events("pull_request.finalized") | map(select(.payload | merged($pr) and .task_id == "build"))) as $final_issues
        | [$record.reports[]? | select(.request_id == $merger.request_id and .session_attempt == $merger.current_attempt and
            .author.session == $sessions[0] and .evidence.end_commit == $pr.merge_commit_sha and
            any(.evidence.pull_requests[]?; member($pr) and .head == $pr.head.sha))] as $reports
        | if (any($run.waits[]?; . as $wait | .attempt_id == $merger.current_attempt and
            .state == "woken" and .delivered_at != null and .delivered_at < .deadline and
            (.ends_on | length) == 1 and
            any(.ends_on[]?; .type == "merge_queue.entry_changed" and (.id // "") == "") and
            any($queue[]; . as $event | .event_seq > $wait.declared_event_seq and
              (.event_seq < $finalizations[0].event_seq or ($finalizations | length) == 0) and
              any($entries[]; . as $entry | .payload.entry_id == $event.payload.entry_id and
                any($bindings[]; .seq < $entry.seq)))) | not)
          then fail("the issue's queue event did not wake the merger's declared wait before its deadline")
          elif ($finalizations | length) != 1 or ($final_issues | length) != 1 or
            (any($record.finalized[]?; merged($pr) and .task_id == "build" and .base_ref == $run.base and .protected_base and .in_delivery_set) | not)
          then fail("Dispatch did not finalize the bound pull request as merged")
          elif (any($run | engine_events("work.report_recorded") | .[]; .event_seq > $finalizations[0].event_seq and
              .payload.request_id == $merger.request_id and .payload.session_attempt == $merger.current_attempt and
              .payload.late == false and (.payload.outcome == "pass" or .payload.outcome == "done")) | not) or
            ($reports | length) == 0
          then fail("the merger did not report after Dispatch finalized the exact merge")
          elif ($run.deliveries | type) != "array" then unknown("Dispatch finalization delivery records are unread")
          else
            [$run.deliveries[] | . as $delivery |
              select(.seq == $final_issues[0].seq and .session_id == $sessions[0] and
                (.published_destinations | index("notifications.agent." + $sessions[0])) != null and
                (.payload | merged($pr) and .head == $pr.head.sha and .base_ref == $run.base and .protected_base == true) and
                any($reports[]; .report_id != null and .report_id == $delivery.report_id))] | first as $delivery
            | if $delivery == null then fail("no matching finalization delivery reached the merger before its report")
              elif ($delivery.event_id | type) != "string" or ($delivery.reported_at | type) != "number"
              then unknown("Dispatch finalization event ID or merger report time is unread")
              else ($run | private_receipts($delivery.event_id; $sessions[0])) as $receipts
                | ($receipts | min) as $received
                | if any($receipts[]; . == null) then unknown("no recognized private finalization card for \($delivery.event_id) in \($sessions[0])")
                  elif $received != null and $received > $delivery.reported_at
                  then fail("the merger reported before its session received finalization")
                  elif ($received != null and $received + 0.001 <= $delivery.reported_at) or
                    ($received == null and ($delivery.published_at | type) == "number" and
                     $delivery.published_at < $delivery.reported_at)
                  then {code: 0, verdict: "PASS merger-submits: ready and bound, queue wake, train merge, Dispatch finalization delivery, and merger report"}
                  else unknown("no session receipt before the report; all-destinations published_at=\($delivery.published_at), reported_at=\($delivery.reported_at), destinations=\($delivery.published_destinations | tojson)")
                  end
              end
          end
      end
  end
end
