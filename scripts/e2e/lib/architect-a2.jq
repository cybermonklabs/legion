include "architect-a2-close";

def require($condition; $message): if $condition then . else error($message) end;
def of_role($work; $role): [$work.session_requests[] | select(.role == $role)];
def credited_for($credited; $request): [$credited[] | select(.request_id == $request.request_id)];
def credit_seq($opened; $report):
  [$opened[] | select(.payload.kind == "report" and .payload.source_kind == "handoff" and
    .payload.source_id == $report.handoff_id) | .seq] | first;
def start_seq($starts; $request): [$starts[] | select(.payload.request_id == $request.request_id) | .seq] | first;

$record[0] as $work
| issue_events($events[0]) as $page
| [$page[] | select(.type == "work.session_requested")] as $starts
| [$page[] | select(.type == "work.obligation_opened")] as $opened
| [$page[] | select(.type == "issue.closed")] as $closed
| [$work.reports[] | select(.credited == true)] as $credited
| of_role($work; "implementer") as $implementer
| of_role($work; "tester") as $tester
| of_role($work; "retro") as $retro
| of_role($work; "merger") as $merger
| require($work.mode == "a2" and $work.issue_key == $issue; "the work record is not the A2 issue's")
| require(($implementer | length) == 1 and ($tester | length) == 1 and ($retro | length) == 1 and
    ($merger | length) == 1 and ($work.session_requests | length) == 4;
    "expected one A2 implementer, tester, retro and merger request")
| require(([$starts[].payload.request_id] | sort) == ([$work.session_requests[].request_id] | sort) and
    all($starts[]; .payload.run_epoch == $work.run_epoch and .payload.mode == "a2" and
      .payload.mode_epoch == $work.mode_epoch);
    "session request events do not match the work record")
| require(all($work.session_requests[]; . as $request | credited_for($credited; $request) as $reports
      | ($reports | length) == 1 and $reports[0].attempt == $request.holder.attempt and
        $reports[0].author == $request.holder.session) and
    ($credited | length) == ($work.session_requests | length) and
    ([$credited[].attempt] | unique | length) == ($credited | length);
    "each attempt does not have exactly one credited report")
| credited_for($credited; $implementer[0])[0] as $built
| credited_for($credited; $tester[0])[0] as $tested
| credited_for($credited; $merger[0])[0] as $merger_report
| require($tested.author != $built.author; "the tester's pass came from the implementer's session")
| require([$work.session_requests[].holder.session] | all(type == "string" and length > 0) and
    length == (unique | length);
    "each request is not held by a session of its own")
| credit_seq($opened; $built) as $built_at
| credit_seq($opened; $tested) as $tested_at
| credit_seq($opened; $merger_report) as $merger_reported_at
| require([$built_at, $tested_at, $merger_reported_at] | all(type == "number");
    "a credited report opened no report obligation")
| require(start_seq($starts; $tester[0]) > $built_at;
    "the tester was requested before the implementer's credited report")
| require($tested.outcome == "pass"; "the tester's credited report is not a pass")
| require(start_seq($starts; $merger[0]) > $tested_at and start_seq($starts; $retro[0]) > $tested_at;
    "the merger or retro was requested before the tester's credited pass")
| require($work.delivery_set != null and $work.delivery_set.delivers == "repository" and
    any($work.delivery_set.pull_requests[]; .repo == $repo and .task_id == $implementer[0].task_id);
    "the delivery set does not bind the implementer's pull request")
| protected_merges($work; $repo) as $merges
| require(($merges | length) == 1 and ($merges[0].merged_commit | type == "string" and test("^[0-9a-f]{40}$")) and
    any($work.delivery_set.pull_requests[]; .repo == $repo and .number == $merges[0].number);
    "the bound pull request did not finalize as one protected merge")
| finalization_events($page; $merges[0]) as $finalized
| require(($finalized | length) == 1 and $finalized[0].seq > start_seq($starts; $merger[0]);
    "the protected merge was not finalized once after the merger request")
| require($merger_reported_at > $finalized[0].seq and $merger_report.evidence.end_commit == $merges[0].merged_commit;
    "the merger did not report the merged commit after the protected merge")
| require(pending_close_refused($page; $work; $repo; $pending_close[0]) and
    $pending_close[0].current_revision < $merger_reported_at and
    all($work.decisions[]; .decision_id != $pending_close[0].request_id);
    "verified close was not refused for the pending after_merge check between the merge and the merger's report")
| [$work.decisions[] | select(any(.actions[]; .kind == "close"))] as $closes
| require(($closes | length) == 1 and ($closes[0].actions | length) == 1 and
    $closes[0].actions[0].result == "verified" and
    $closes[0].record_revision == ([$work.decisions[].record_revision] | max) and
    $work.delivery_set.record_revision < $closes[0].record_revision;
    "the record does not hold one verified close after its delivery set")
| require(($closed | length) == 1 and $closed[0].seq > $merger_reported_at and
    $closed[0].actor.kind == "session" and $closed[0].actor.id == $custodian and
    (basis_at($page; $closed[0].seq) | . != null and .payload.holds == true);
    "the issue did not close once through the architect's verified close on a holding basis")
| require(all($page[] | select(.type == "issue.updated" and ((.payload.changed // []) | index("status")) != null);
      .seq < $closed[0].seq);
    "the issue changed status after its verified close")
| [$work.decisions[].actions[] | select(.action_id == $implementer[0].request_id)] as $built_action
| require(($built_action | length) == 1 and $built_action[0].checkout.base == $overlay_base;
    "the implementer's request did not name the overlay branch as its checkout base")
| require(($overlay_marker | length) > 0 and
    ([$work.reports[] | select(.request_id == $implementer[0].request_id)] | tostring | contains($overlay_marker) | not);
    "the implementer's report carries the run's overlay marker")
| require(all($work.session_requests[]; . as $request
      | [$samples[0][] | select(.requestId == $request.request_id)] as $seen
      | ($seen | length) > 0 and all($seen[]; .runEpoch == $work.run_epoch) and
        any($seen[]; .attempt == $request.holder.attempt));
    "legion state did not show each request's attempt at the issue's run epoch")
| require(all($credited[]; . as $report
      | [$audit[0][] | select(.attempt == $report.attempt and .request_id == $report.request_id and
          .run_epoch == $work.run_epoch)] as $rows
      | ([$rows[] | select(.state == "starting") | .seq] | min) as $starting
      | ([$rows[] | select(.state == "running") | .seq] | min) as $running
      | $starting != null and $running != null and $starting < $running);
    "the daemon audit did not record starting before running for each credited attempt")
| "PASS architect-a2: \($work.session_requests | length) requests, \($credited | length) credited reports on as many attempts, the tester's pass before the merger request, one protected merge and one verified close"
