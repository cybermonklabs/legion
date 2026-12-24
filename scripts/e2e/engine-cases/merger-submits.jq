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
def read_call: .name == "dispatch_work_read" or
  (.name == "bash" and (command | test("\\bdispatch[[:space:]]+work[[:space:]]+read\\b"))) or
  (.name == "dispatch" and (.arguments.command == "work read" or .arguments.op == "work read"));
def report_call: .name == "report" or (.name == "legion" and .arguments.op == "report") or
  (.name == "bash" and (command | test("\\bdispatch[[:space:]]+work[[:space:]]+report\\b"))) or
  (.name == "dispatch" and (.arguments.command == "work report" or .arguments.op == "work report"));
def read_then_report($pr):
  reduce .transcript[] as $msg ({ids: [], read: false, report: false};
    if $msg.message.role == "toolResult" then
      if ($msg.message.isError != true and ($msg.message.toolCallId as $id | .ids | index($id) != null)) and
        any($msg.message.content[]? | select(.type == "text") | .text | fromjson? |
          (.finalized // .) | if type == "array" then .[] else . end; merged($pr))
      then .read = true else . end
    else
      reduce calls($msg) as $call (.;
        if ($call | read_call) then .ids += [$call.id]
        elif ($call | report_call) and .read then .report = true
        else . end)
    end) | .report;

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
            (any($record.reports[]?; .request_id == $merger.request_id and .session_attempt == $merger.current_attempt and
              .author.session == $sessions[0] and .evidence.end_commit == $pr.merge_commit_sha and
              any(.evidence.pull_requests[]?; member($pr) and .head == $pr.head.sha)) | not)
          then fail("the merger did not report after Dispatch finalized the exact merge")
          elif ($run | read_then_report($pr) | not) then fail("the merger did not read the finalized merge before reporting")
          else {code: 0, verdict: "PASS merger-submits: ready and bound, queue wake, train merge, Dispatch finalization, and merger report"}
          end
      end
  end
end
