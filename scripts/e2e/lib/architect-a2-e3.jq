include "architect-a2-close";

def sole: if length == 1 then .[0] else null end;
def observed: (type == "array" or type == "object" or type == "string") and length > 0;
def sha: type == "string" and test("^[0-9a-f]{40}$");
def events($type): issue_events($issue_events[0] // []; $type);
def event_for($type; $request): [events($type)[] | select(.payload.request_id == $request)] | sole;
def start($request): event_for("work.session_requested"; $request.request_id);
def decision($work; $request):
  start($request) as $start | [$work.decisions[] | select(.decision_id == $start.payload.decision_id)] | sole;
def action($work; $request):
  start($request) as $start | [decision($work; $request).actions[]? |
    select(.action_id == $start.payload.action_id and .kind == "session_request" and
      .task_id == $request.task_id and .role == $request.role)] | sole;
def request($id): [$record[0].session_requests[]? | select(.request_id == $id)] | sole;
def role_requests($task; $role): [$record[0].session_requests[]? | select(.task_id == $task and .role == $role)];
def reports($request): [$record[0].reports[]? | select(.request_id == $request.request_id and
  .session_attempt == $request.current_attempt and .author.session == $request.session_id and .late == false)];
def report_head($pr; $head): any(.evidence.pull_requests[]?; .number == $pr and .head == $head and
  (.repo | ascii_downcase) == ($repo | ascii_downcase));
def exact($side; $head): .commit == $head and (.repo | ascii_downcase) == ($repo | ascii_downcase) and
  (.ref | sub("^refs/heads/"; "")) == ("legion/" + $issue + "-" + $side) and .pod_key == null;
def state_matches($probe): .requestId == $probe.request and .attemptId == $probe.attempt and
  .issue == $issue and .role == $probe.role and .state == "running";
def task_binding($task; $number): any(.pull_requests[]?; .task_id == $task and .number == $number and
  (.repo | ascii_downcase) == ($repo | ascii_downcase));
def counted($check; $session; $head; $verdict): any($results[0].checks[]?; .id == $check and
  any(.results[]?; .session == $session and .commit_sha == $head and .verdict == $verdict and .retracted == null));
def standing_result($check): any($results[0].checks[]?; .id == $check and .pass_stands.answer == "yes");
def content_result($request; $side; $head; $report):
  ([$content[0][]? | select(.request == $request.request_id and .attempt == $request.current_attempt and
    .role == "tester" and .side == $side and .head == $head)] | sole) as $probe |
  $probe.control == "fail" and ($probe.verdict == "fail" or
    ($probe.verdict == "pass" and $probe.actual == ($side + " " + $issue))) and
  $report.outcome == $probe.verdict and counted($side + "-content"; $request.session_id; $head; $probe.verdict);
def received_input($request; $log):
  any($handles[0][]?; .request == $request.request_id and .attempt == $request.current_attempt and
    (.prompt | split("\n### Inputs\n") | .[1] // "" | split("\n") | index("- Failing check `left-ci`: " + $log)) != null);
def row($n; $name; $observed; holds):
  if ($observed | not) then "UNKNOWN row \($n): \($name) (missing evidence)"
  elif (try holds catch false) then "PASS row \($n): \($name)"
  else "FAIL row \($n): \($name)" end;

def answered($request; $answer):
  [events("request.answered")[] | select(.payload.request_id == $request and
    .payload.request_kind == "work_decision" and .payload.answer == $answer)] | sole;

def e5_rows($proof; $work; $pr; $architect):
  (role_requests("right"; "implementer") | sole) as $author |
  (role_requests("right"; "tester") | sole) as $tester |
  (role_requests("right"; "reviewer") | map(select(.session_id != null)) | sole) as $reviewer |
  (reports($author) | sole) as $self |
  (reports($tester) | sole) as $independent |
  $self.evidence.end_commit as $head |
  ([events("work.obligation_opened")[] | select(.payload.source_kind == "pull_request" and
    .payload.kind == "attester_missing" and .payload.source_id == ($issue + ":right:" + ($head // "")))] | sole) as $owed |
  $proof.independent_before as $before |
  $proof.independent_after as $after |
  (role_requests("right"; "merger") | sole) as $merger |
  (events("defect.recorded") | sole) as $defect |
  (events("defect.withdrawn") | sole) as $withdrawn |
  answered($proof.defect_close; "refused") as $held |
  answered($proof.child_verified; "refused") as $refused |
  answered($proof.child_cancelled; "committed") as $cancel |
  ([$work.decisions[]? | select(.decision_id == $cancel.payload.result.decision_id) |
    .actions[]? | select(.kind == "close")] | sole) as $action |
  (issue_events($proof.child_events // []; "issue.status_changed") |
    map(select(.payload.new_status == "done")) | sole) as $child_close |
  (events("issue.status_changed") | map(select(.payload.new_status == "done")) | sole) as $root_close |
  [
    row(6; "the author's pass holds the PR until a fresh tester passes its exact head";
      (all([$before,$after,$author,$tester,$self,$independent][]; observed));
      $before.block_id == ("independent_pass:" + $repo + "#" + ($pr.right.number | tostring)) and
      $after.block_id == $before.block_id and
      all([$before, $after][]; any(.compared_with[]; .repo == $repo and
        .pull_request == $pr.right.number and .commit == $head)) and
      $before.pass_stands.answer == "no" and $before.pass_stands.reason == "no_result" and
      $after.pass_stands.answer == "yes" and
      $self.outcome == "pass" and ($self | report_head($pr.right.number; $head)) and
      $owed != null and event_for("work.report_recorded"; $author.request_id).seq <= $owed.seq and
      $tester.session_id != $author.session_id and $tester.current_attempt != $author.current_attempt and
      ($tester | start(.).seq) > $owed.seq and
      (action($work; $tester) | .agent_key == null and .checkout.commit == $head) and
      $independent.outcome == "pass" and ($independent | report_head($pr.right.number; $head)) and
      event_for("work.report_recorded"; $tester.request_id).seq < start($reviewer).seq and
      event_for("work.report_recorded"; $tester.request_id).seq < start($merger).seq),
    row(7; "the worker's Dispatch defect holds verified close until the architect withdraws it";
      (all([$proof.defect_close,$work.session_requests,$issue_events[0]][]; observed));
      $defect != null and $withdrawn != null and $held != null and $merger != null and
      $defect.payload.state == "open" and $defect.payload.task_id == "right" and
      $defect.payload.reporter.session == $merger.session_id and
      any(events("work.obligation_opened")[]; .payload.kind == "defect" and
        .payload.source_id == $defect.payload.defect_id and .seq < $held.seq) and
      $defect.seq < $held.seq and $held.actor.id == $architect and
      $held.payload.reason == "close_basis_unmet" and
      ($held.payload.result.unmet | map([.condition,.ref])) == [["defect",$defect.payload.defect_id]] and
      $withdrawn.payload.defect_id == $defect.payload.defect_id and
      $withdrawn.payload.state == "withdrawn" and $withdrawn.actor.id == $architect and
      $root_close != null and $held.seq < $withdrawn.seq and $withdrawn.seq < $root_close.seq),
    row(8; "the current parent cannot verify an undelivered child, but can cancel it with a reason";
      (all([$proof.child,$proof.child_events,$proof.child_verified,$proof.child_cancelled,$issue_events[0]][]; observed));
      $proof.child != $issue and $refused != null and $cancel != null and $child_close != null and
      $refused.actor.id == $architect and $cancel.actor.id == $architect and $refused.seq < $cancel.seq and
      $refused.payload.reason == "close_basis_unmet" and
      any($refused.payload.result.unmet[]; .condition == "delivery") and
      $cancel.payload.result.decision_id == $proof.child_cancelled and
      $action.target_issue == $proof.child and $action.result == "cancelled" and ($action.reason | observed) and
      $child_close.payload.writer_kind == "architect" and $child_close.payload.request_id == $proof.child_cancelled and
      $child_close.payload.reason == "cancelled_by_parent" and
      (issue_events($proof.child_events; "pull_request.finalized") | length) == 0)
  ];

$record[0] as $work
| $overlap[0] as $live
| $keyed[0] as $copy
| $failed[0] as $check
| $check.head_sha as $first
| $check.html_url as $log
| $pulls[0] as $pr
| ([$live.attached[]? | select(.slot == "left-review")] | sole) as $initial_review
| ([$live.attached[]? | select(.slot == "left-test")] | sole) as $initial_test
| ([$live.attached[]? | select(.slot == "right-implement")] | sole) as $right
| request($initial_review.request) as $review_request
| request($initial_test.request) as $test_request
| request($copy.request) as $copy_request
| request($mismatch[0].request) as $bad_request
| (role_requests("left"; "implementer") | sort_by(start(.).seq)) as $builds
| $builds[1] as $fix
| (reports($review_request) | sole) as $prior
| (reports($test_request) | sole) as $initial_result
| (reports($copy_request) | sole) as $right_review
| ([role_requests("left"; "reviewer")[] | select(.request_id != $review_request.request_id and
    .request_id != $bad_request.request_id)] | sole) as $followup
| ($standing[0] // {}) as $stand
| $stand.right_before.head as $right_head
| ([$binds[0][]? | . as $binding | events("request.answered")[] | select(
    .payload.request_kind == "delivery_set" and .payload.answer == "committed" and
    .payload.result.record_revision == $binding.record_revision) | $binding + {seq, actor}]) as $binding_events
| (events("issue.claimed") | last | .payload.claim.actor.id) as $architect
| [$work.session_requests[]? | select(.request_id != $bad_request.request_id)] as $workers
| ([$engine[0][]? | select(.type == "issue.status_changed" and .payload.new_status == "done")] | sole) as $close
| [
  row(1; "two protected deliveries, bound on report and after retro/merger requests, with a typed wait and verified close";
    (all([$work.tasks,$work.obligations,$binding_events,$prewait[0],$premerge[0],$waits[0],$attempts[0].engineAttempts,$engine[0],$work.finalized][]; observed));
    $work.issue_key == $issue and $work.mode == "a2" and ($architect | observed) and
    ($work.tasks | map(.task_id) | sort) == ["left","right"] and ($work.finalized | length) == 2 and
    ($pr.left.number != $pr.right.number) and ($work.delivery_set.pull_requests | length) == 2 and
    ([events("work.obligation_opened")[] | .payload.obligation_id] | unique) ==
      ($work.obligations | map(.obligation_id) | sort) and
    all($work.obligations[]; . as $owed |
      if $owed.kind == "pull_request_unbound" then
        $owed.state == "cancelled" and $owed.cancel_reason == "premise_stale" and
        ([events("work.obligation_cancelled")[] | select(.payload.obligation_id == $owed.obligation_id and
          .payload.reason == "premise_stale")] | length) == 1
      else
        $owed.state == "decided" and
        ([events("work.obligation_decided")[] | select(.payload.obligation_id == $owed.obligation_id)] | length) == 1
      end) and
    all($work.tasks[]; .task_id as $task | $pr[$task] as $gh |
      (role_requests($task; "implementer") | sort_by(start(.).seq) | first) as $builder |
      (role_requests($task; "retro") | sole) as $retro | (role_requests($task; "merger") | sole) as $merge |
      ([$premerge[0][] | select(.request == $merge.request_id and .attempt == $merge.current_attempt and
        .number == $gh.number and .head == $gh.head.sha)] | sole | .binding) as $before_merge |
      ([events("pull_request.finalized")[] | select(.payload.number == $gh.number and
        .payload.merged_commit == $gh.merge_commit_sha and .payload.outcome == "merged")] | first) as $landed |
      ([events("work.task_terminal")[] | select(.payload.task_id == $task)] | sole) as $terminal |
      .state == "done" and (.needs | length) == 0 and $terminal.payload.outcome == "done" and
      $terminal.actor.kind == "session" and $terminal.actor.id == $architect and $terminal.seq > $landed.seq and
      $builder != null and $retro != null and $merge != null and $landed != null and
      (reports($builder) | any(.[]; any(.evidence.pull_requests[]?; .number == $gh.number and
        (.repo | ascii_downcase) == ($repo | ascii_downcase)))) and
      any($binding_events[]; .actor.kind == "session" and .actor.id == $architect and
        task_binding($task; $gh.number) and .seq > event_for("work.report_recorded"; $builder.request_id).seq and
        .seq < ([role_requests($task; "reviewer")[],role_requests($task; "tester")[]] | map(start(.).seq) | min)) and
      $before_merge.obsolete == false and
      any($binding_events[]; .actor.kind == "session" and .actor.id == $architect and
        task_binding("left"; $pr.left.number) and task_binding("right"; $pr.right.number) and
        .record_revision == $before_merge.record_revision and
        .seq > start($retro).seq and .seq > start($merge).seq and .seq < $landed.seq and
        .record_revision > decision($work; $retro).record_revision and .record_revision > decision($work; $merge).record_revision) and
      ($work.delivery_set | task_binding($task; $gh.number)) and $gh.merged and $gh.merged_by.login == $merger and
      any($work.finalized[]; .task_id == $task and .number == $gh.number and .protected_base and .in_delivery_set and
        .base_ref == "main" and .outcome == "merged" and .merged_commit == $gh.merge_commit_sha) and
      any(reports($merge)[]; .outcome == "done" and .evidence.end_commit == $gh.merge_commit_sha) and
      standing_result($task + "-merged") and counted($task + "-merged"; $merge.session_id; $gh.merge_commit_sha; "pass")) and
    any($waits[0][]; . as $wait | $wait.state == "woken" and
      any($attempts[0].engineAttempts[]?; .attemptId == $wait.attempt_id and .sessionId == $architect and .role == "architect" and .issue == $issue) and
      $wait.delivered_at_deadline == false and $wait.seconds_until_deadline > 0 and
      any($prewait[0][]; .wait_id == $wait.wait_id and .attempt_id == $wait.attempt_id and
        .ends_on == $wait.ends_on and .declared_event_seq == $wait.declared_event_seq and .state == "open" and .before_deadline) and
      any($workers[] | select(.role == "merger"); .request_id as $id |
        $wait.ends_on == [{type:"session.fact_recorded",request_id:$id,state:"running"}] and
        any($engine[0][]; .type == "session.fact_recorded" and .payload.request_id == $id and
          .payload.state == "running" and .event_seq > $wait.declared_event_seq))) and
    $close.payload.writer_kind == "architect" and $close.payload.reason == "close" and
    any($engine[0][]; .type == "issue.close_basis" and .payload.holds and .event_seq < $close.event_seq)),
  row(2; "three simultaneous workers in one shared copy and one keyed worker in a distinct copy";
    (all([$live.attached,$live.state.engineAttempts,$copy,$keyed_state[0].engineAttempts][]; observed) and
      $initial_review != null and $initial_test != null and $right != null);
    ($live.attached | length) == 3 and
    ([$initial_review.role,$initial_test.role,$right.role] == ["reviewer","tester","implementer"]) and
    ($live.attached | map(.attempt) | unique | length) == 3 and
    ($live.attached | map(.directory) | unique | length) == 1 and
    ($live.attached | map(.inode) | unique | length) == 1 and
    all($live.attached[]; . as $probe | $probe.alive and ($probe.directory | observed) and ($probe.inode | observed) and
      any($live.state.engineAttempts[]; state_matches($probe))) and
    $copy_request.role == "reviewer" and (action($work; $copy_request).checkout.copy_key | observed) and
    $copy.directory != $right.directory and $copy.inode != $right.inode and
    ($copy.directory | observed) and ($copy.inode | observed) and $copy.alive and any($keyed_state[0].engineAttempts[]; state_matches($copy))),
  row(3; "shared exact target ref without switching HEAD, exact keyed checkout, and mismatch delivered";
    (all([$initial_review,$initial_test,$right,$copy,$mismatch[0],$work.session_facts][]; observed));
    $review_request.task_id == "left" and $test_request.task_id == "left" and request($right.request).task_id == "right" and
    all([$initial_review,$initial_test][]; . as $probe |
      (action($work; request($probe.request)).checkout | exact("left"; $first) and .copy_key == null) and
      $probe.target_ref == ("refs/legion/target/" + $probe.request) and $probe.target == $first and
      ($right.head | sha) and $probe.head == $right.head and
      $probe.branch == $right.branch) and
    ($right_head | sha) and $copy.head == $right_head and
    (action($work; $copy_request).checkout | exact("right"; $right_head)) and
    $bad_request.role == "reviewer" and (action($work; $bad_request).checkout | exact("right"; $first)) and $first != $right_head and
    $mismatch[0].state == "failed" and $mismatch[0].cause == "checkout_mismatch" and
    any($work.session_facts[]; .request_id == $bad_request.request_id and .session_attempt == $mismatch[0].attempt and
      .state == "failed" and .cause == "checkout_mismatch") and
    any(events("session.fact_recorded")[]; .payload.request_id == $bad_request.request_id and
      .payload.state == "failed" and .payload.cause == "checkout_mismatch")),
  row(4; "applicable gate failure reached the tester and handle inputs; independent content result and keyed fix";
    (all([$check,$notices[0],$handles[0],$content[0],$results[0].checks,$gates[0].left][]; observed));
    $check.name == "gate" and $check.conclusion == "failure" and $check.app.slug == "github-actions" and
    ($check.id | type == "number" and . > 0) and ($log | startswith("https://github.com/" + $repo + "/")) and
    ($first | sha) and ($pr.left.head.sha | sha) and $pr.left.head.sha != $first and
    any($notices[0][]; .target == ("session:" + $test_request.session_id) and .session_id == $test_request.session_id and
      .author.id == "dispatch-check-states" and .state == "sent" and (.envelope_id | observed) and (.body | contains($log))) and
    received_input($test_request; $log) and received_input($fix; $log) and
    any(events("check.state_changed")[]; .payload.head == $first and .payload.check == "left-ci" and
      .payload.state == "no" and .payload.reason == "fail" and (.payload.pull_requests | index($pr.left.number)) != null) and
    $prior.outcome == "fail" and ($prior | report_head($pr.left.number; $first)) and
    ($initial_result | report_head($pr.left.number; $first)) and content_result($test_request; "left"; $first; $initial_result) and
    ([$initial_result.summary,$initial_result.evidence.link] | map(. // "") | join(" ") | contains($log)) and
    ($builds | length) == 2 and $fix.current_attempt != $builds[0].current_attempt and
    ($builds[0].agent_key | type == "string" and length > 0) and $fix.agent_key == $builds[0].agent_key and
    (action($work; $fix) as $repair | $repair.agent_key == $builds[0].agent_key and
      ($repair.checkout | exact("left"; $first)) and ($repair.brief | contains($log)) and
      any(reports($builds[0])[]; .report_id as $id | ($repair.inputs | index($id)) != null)) and
    event_for("work.report_recorded"; $review_request.request_id).seq < start($fix).seq and
    event_for("work.report_recorded"; $test_request.request_id).seq < start($fix).seq and
    any(reports($fix)[]; .evidence.end_commit == $pr.left.head.sha and (.outcome == "pass" or .outcome == "done")) and
    all(["left","right"][]; . as $task | any($gates[0][$task][]?; .name == "gate" and .conclusion == "success" and
      .app.slug == "github-actions" and .head_sha == $pr[$task].head.sha) and $pr[$task].merged)),
  row(5; "worker attempt identities, authenticated review rounds, and own-push versus base-merge standing";
    (all([$attempts[0].engineAttempts,$work.reports,$reviews[0],$recovered[0],
      $stand.left_before.review,$stand.left_after.review,$stand.right_before.review,$stand.right_after.review,
      $stand.left_before.acceptance,$stand.left_after.acceptance,$stand.right_before.acceptance,$stand.right_after.acceptance,
      $stand.base_merge][]; observed));
    all($workers[]; . as $worker | ($worker.session_id | observed) and ($worker.current_attempt | observed) and
      action($work; $worker) != null and (reports($worker) | length) == 1 and
      any($work.session_facts[]; .request_id == $worker.request_id and .session_attempt == $worker.current_attempt and
        .session_id == $worker.session_id and .state == "running")) and
    all($work.reports[]; . as $report | any($attempts[0].engineAttempts[]; .issue == $issue and
      .requestId == $report.request_id and .attemptId == $report.session_attempt and .sessionId == $report.author.session)) and
    all($workers[] | select(.role == "reviewer"); . as $req | (reports($req) | sole) as $report |
      ($report.outcome == "pass" or $report.outcome == "fail") and
      any($reviews[0][]; . as $proof | .request == $req.request_id and .attempt == $req.current_attempt and
        .login == $reviewer and (.round | observed) and ($report | report_head($pr[$req.task_id].number; $proof.head)) and
        any($work.review_verdicts[]?; .round_id == $proof.round and .evidence_id == $report.report_id and .independent and
          .verdict == (if $report.outcome == "pass" then "approve" else "changes" end) and
          any(.reviewed[]?; .number == $pr[$req.task_id].number and .head == $proof.head)))) and
    $followup != null and (action($work; $review_request).inputs | index($prior.report_id)) == null and
    (action($work; $followup).inputs | index($prior.report_id)) != null and
    any($recovered[0][]; .request == $followup.request_id and .attempt == $followup.current_attempt and .report == $prior) and
    any(reports($followup)[]; . as $report | .outcome == "pass" and report_head($pr.left.number; $pr.left.head.sha) and
      any($work.review_verdicts[]?; .evidence_id == $report.report_id and .verdict == "approve" and .standing == "holds")) and
    $stand.left_before.head == $first and $stand.left_after.head == $pr.left.head.sha and $first != $stand.left_after.head and
    any($stand.left_before.review[]; . as $old | .evidence_id == $prior.report_id and .standing == "holds" and
      any($stand.left_after.review[]; .evidence_id == $old.evidence_id and .standing == "stale")) and
    any($stand.left_before.acceptance[]; . as $old | .task_id == "left" and .accepted_commit == $first and
      (.evidence_id | observed) and .standing == "holds" and
      any($stand.left_after.acceptance[]; .evidence_id == $old.evidence_id and .standing == "stale")) and
    $stand.right_after.head == $pr.right.head.sha and $stand.right_after.head != $right_head and
    $stand.base_merge.sha == $stand.right_after.head and ($stand.base_merge.parents | map(.sha)) == [$right_head,$pr.left.merge_commit_sha] and
    any($stand.right_before.review[]; . as $old | .evidence_id == $right_review.report_id and .verdict == "approve" and .standing == "holds" and
      any($stand.right_after.review[]; .evidence_id == $old.evidence_id and .standing == "holds")) and
    any($stand.right_before.acceptance[]; . as $old | .task_id == "right" and .accepted_commit == $right_head and
      (.evidence_id | observed) and .standing == "holds" and
      any($stand.right_after.acceptance[]; .evidence_id == $old.evidence_id and .standing == "holds")) and
    all(["left","right"][]; . as $task | (if $task == "left" then $pr.left.head.sha else $right_head end) as $tested |
      standing_result($task + "-content") and
      any(role_requests($task; "tester")[]; . as $tester | any(reports($tester)[]; . as $report | .outcome == "pass" and
        report_head($pr[$task].number; $tested) and content_result($tester; $task; $tested; $report))) and
      ([role_requests($task; "tester")[] | select((action($work; .).checkout.commit) == $pr.right.head.sha and $task == "right")] | length) == 0))
]
| . + (if $e5 == [null] then [] else e5_rows($e5[0]; $work; $pr; $architect) end) as $rows
| $rows[], (if all($rows[]; startswith("PASS ")) then "PASS architect-a2-e3" else error("architect-a2-e3 evidence did not pass all rows") end)
