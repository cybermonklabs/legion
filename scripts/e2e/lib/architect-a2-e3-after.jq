def present: (type == "object" or type == "array" or type == "string") and length > 0;
def sha: type == "string" and test("^[a-f0-9]{40}$");
def row($id; $text; $seen; holds):
  if ($seen | not) then "UNKNOWN \($id): \($text) (missing evidence)"
  elif (try holds catch false) then "PASS \($id): \($text)"
  else "FAIL \($id): \($text)" end;
def delivery:
  .fault as $f |
  ($f.head | sha) and ($f.url | startswith("https://github.com/" + $repo + "/")) and
  .check_run.id == $f.id and .check_run.head_sha == $f.head and .check_run.conclusion == "failure" and
  .check_run.app.slug == "github-actions" and .check_run.html_url == $f.url and
  .event.head == $f.head and .event.check == $f.check and .event.state == "no" and .event.reason == "fail" and
  (.event.pull_requests | index($f.pull)) != null and
  .tester.role == "tester" and .tester.task_id == $f.task and .tester.head == $f.head and
  .notice.session_id == .tester.session_id and .notice.state == "sent" and (.notice.envelope_id | present) and
  (.notice.body | contains($f.url)) and .worker.role == "implementer" and .worker.task_id == $f.task and .worker.head == $f.head and
  (.original.agent_key | type == "string" and length > 0) and .worker.agent_key == .original.agent_key and
  (.original.current_attempt | present) and .worker.current_attempt != .original.current_attempt and
  .handle.request == .worker.request_id and .handle.attempt == .worker.current_attempt and
  (.handle.prompt | split("### Inputs\n") | .[1] // "" | split("\n") | index("- Failing check `" + $f.check + "`: " + $f.url)) != null;
def authored($worker): .request_id == $worker.request_id and .session_attempt == $worker.current_attempt and
  .author.session == $worker.session_id and .late == false and (.outcome == "pass" or .outcome == "done");
def fix_rows:
  . as $t | $t.left.fault as $left | $t.right.fault as $right |
  [row("delivery"; "distinct failures on bound PR heads reached their testers and fix inputs";
    all([$t.left.check_run,$t.right.check_run,$t.left.failed_log,$t.right.failed_log][]; present);
    $left.id != $right.id and $left.url != $right.url and $t.left.failed_log != $t.right.failed_log and
    ($t.left | delivery) and ($t.right | delivery)),
  row("regression"; (if $t.regression.pull.head.sha == $left.head then "left PR still points at the failing head"
    else "fix removed the failure input, passed gate and did not rerun the bad head" end);
    all([$t.regression.pull,$t.regression.job,$t.regression.runs,$t.regression.report][]; present);
    $t.regression as $r | $r.pull.head.sha as $head |
    $r.job.id == $left.id and $r.job.run_attempt == 1 and any($r.runs[]; .id == $r.job.run_id) and
    all($r.runs[]; .head_sha == $left.head and .run_attempt == 1) and
    $r.pull.number == $left.pull and $r.pull.merged and ($head | sha) and $head != $left.head and
    $r.compare.status == "ahead" and $r.compare.ahead_by > 0 and
    $r.introduced.status == "ahead" and $r.introduced.ahead_by == 1 and
    any($r.introduced.files[]?; .filename == ".fail-me" and .status == "added") and
    any($r.compare.files[]?; .filename == ".fail-me" and .status == "removed") and
    ($r.report | authored($t.left.worker) and .evidence.end_commit == $head) and
    any($r.passed[]?; .head_sha == $head and .name == "gate" and .conclusion == "success" and .app.slug == "github-actions")),
  row("retry"; "the fixer recorded the outside failure before one job-only retry at the same head";
    all([$t.retry.first,$t.retry.latest,$t.retry.call,$t.retry.pull,$t.retry.report,$t.retry.second_log][]; present) and
      ($t.retry.handoffs | type == "array");
    $t.retry as $r | $t.right.worker as $worker |
    $r.first.event == "pull_request" and $r.latest.event == "pull_request" and $r.first.id == $r.latest.id and
    $r.first.run_attempt == 1 and $r.latest.run_attempt == 2 and $r.first.head_sha == $right.head and $r.latest.head_sha == $right.head and
    $r.first_job.id == $right.id and $r.first_job.run_id == $r.first.id and $r.first_job.run_attempt == 1 and
    $r.second_job.id != $right.id and $r.second_job.run_id == $r.first.id and $r.second_job.run_attempt == 2 and
    $r.first_job.name == "fixture-flaky-once" and $r.first_job.conclusion == "failure" and
    $r.second_job.name == $r.first_job.name and $r.second_job.conclusion == "success" and
    ($t.right.failed_log | contains("E3 fixture: simulated runner fault outside the task change")) and
    ($r.second_log | contains("E3 fixture: runner recovered on retry")) and
    $r.call.request == $worker.request_id and $r.call.attempt == $worker.current_attempt and $r.call.run == $r.first.id and
    $r.call.job == $right.id and $r.call.head == $right.head and $r.call.status == 0 and
    any($r.handoffs[]; .phase == "implement" and .author.kind == "session" and .author.id == $worker.session_id and
      (.created | type == "number") and .created < $r.call.started and
      any((try (.body | fromjson) catch {}).redAtTheHead[]?;
        .repo == $repo and .pull == $right.pull and .head == $right.head and .check == $right.check and
        .run == $r.first.id and .attempt == 1 and .job == $right.id and .log == $right.url and
        (.first_failure | contains("simulated runner fault outside the task change")))) and
    ($r.report | authored($worker) and .evidence.end_commit == $right.head) and
    $r.pull.number == $right.pull and $r.pull.head.sha == $right.head)];
def subject($snapshot; $check):
  [$snapshot.results.checks[]? | select(.id == $check) | .pass_stands.subjects[]? |
    select(.basis.commit == $snapshot.head)] | if length == 1 then .[0] else null end;
def pass_id($snapshot; $check; $worker):
  subject($snapshot; $check) as $s |
  [$snapshot.results.checks[]? | select(.id == $check) | .results[]? | select(.commit_sha == $snapshot.head and
    .session == $worker.session_id and .verdict == "pass" and .retracted == null and .not_counted == null and
    (.id as $id | $s.results | index($id)) != null)] | if length == 1 and $s.answer == "yes" then .[0].id else null end;
def tested($content; $worker):
  any($content[]?; .request == $worker.request_id and .attempt == $worker.current_attempt and .role == "tester" and
    .side == $worker.task_id and .head == $worker.head and .verdict == "pass" and .control == "fail");
def carry_rows:
  . as $t | .own as $own | .base as $base |
  [row("ordinary"; "unrelated own push invalidated the pass and a tester ran and recorded it again";
    all([$own.before,$own.moved,$own.after,$own.compare,$own.requests,$t.content][]; present);
    ([$own.requests[] | select(.head == $own.before.head)] | first) as $before |
    ([$own.requests[] | select(.head == $own.after.head)] | first) as $after |
    ($own.before.head | sha) and ($own.after.head | sha) and $own.before.head != $own.after.head and
    $own.moved.head == $own.after.head and $own.compare.status == "ahead" and $own.compare.ahead_by == 1 and
    ($own.compare.files | map(.filename)) == [$own.path] and
    $before.role == "tester" and $after.role == "tester" and $before.request_id != $after.request_id and
    $before.current_attempt != $after.current_attempt and tested($t.content; $before) and tested($t.content; $after) and
    (pass_id($own.before; "left-content"; $before) | present) and
    subject($own.moved; "left-content").answer == "no" and (subject($own.moved; "left-content").results // []) == [] and
    (pass_id($own.after; "left-content"; $after) | present)),
  row("base-merge"; "Dispatch carried the same independent pass across only a merge of main without a test request";
    all([$base.before,$base.after,$base.commit,$base.requests,$t.content][]; present);
    ([$base.requests[] | select(.head == $base.before.head)] | first) as $before |
    pass_id($base.before; "right-content"; $before) as $id |
    ($base.before.head | sha) and ($base.after.head | sha) and $base.before.head != $base.after.head and
    $base.commit.sha == $base.after.head and [$base.commit.parents[]?.sha] == [$base.before.head,$base.main] and
    $before.role == "tester" and tested($t.content; $before) and ($id | present) and
    subject($base.after; "right-content").answer == "yes" and subject($base.after; "right-content").results == [$id] and
    ($base.requests | length) == 1 and ([$t.content[] | select(.side == "right")] | length) == 1)];

(if $mode == "fix" then fix_rows
 elif $mode == "held" then [row("delivery"; "held check reached its tester";
   (.left.check_run | present) and (.left.event_source | type == "array") and (.left.notice_source | type == "array");
   .left as $arm | $arm.fault as $f |
   any($arm.event_source[]; .type == "check.state_changed" and
     ((.payload.payload // .payload) | .head == $f.head and .check == $f.check and .state == "no")) and
   any($arm.notice_source[]; .session_id == $arm.tester.session_id and .state == "sent" and
     (.envelope_id | present) and (.body | contains($f.url))))]
 elif $mode == "carry" then carry_rows
 else error("unknown after-merge case") end) as $rows |
$rows[], (if all($rows[]; startswith("PASS ")) then "PASS architect-a2-e3-after-merge \($mode)"
          else error("after-merge evidence did not pass") end)
