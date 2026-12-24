def verdict($code; $text): {code:$code, verdict:$text};
def unknown($where; $what): verdict(3; "UNKNOWN \($where): \($what) was not observed");
def fail($where; $what): verdict(1; "FAIL \($where): \($what)");
def text: type == "string" and length > 0;
def sha: type == "string" and test("^[0-9a-f]{40}$");
def rows: type == "array" and length > 0;
def member($p): .repo == $p.base.repo.full_name and .number == $p.number;
def head($p): .number == $p.number and .head == $p.head.sha;
def pr_key($p): "\($p.base.repo.full_name)#\($p.number)";
def check_key($p): "independent_pass:" + pr_key($p);
def events($type): [.events[] | select(.type == $type) | .payload = (.payload.payload // .payload)];
def seq: .seq // .event_seq;
def bound($p; $task): any(.record.delivery_set.pull_requests[]?; member($p) and .task_id == $task);
def finalized($p; $task; $base):
  member($p) and .task_id == $task and .outcome == "merged" and .merged_commit == $p.merge_commit_sha and
  .base_ref == $p.base.ref and .protected_base == ($p.base.ref == $base) and .in_delivery_set == true;
def readable_pull:
  (.pull | type) == "object" and (.pull.number | type) == "number" and (.pull.head.sha | sha) and
  (.pull.base.repo.full_name | text) and (.pull.base.ref | text) and (.pull.merged | type) == "boolean";
def readable_group: all(.group.members, .group.left_out; type == "array") and
  ([.group.members[], .group.left_out[]] | length > 0);
def omission($p; $reason):
  any(.group.left_out[]; head($p) and (.reason == $reason or .own_readiness == $reason)) and
  all(.group.members[]; head($p) | not);
def observes_check($p; $state):
  all(.checks_view.items, .results.checks;
    map(select(.block_id == check_key($p))) | length == 1 and .[0].when == "before_merge" and
    .[0].pass_stands.answer == $state and (if $state == "no" then .[0].pass_stands.reason == "no_result" else true end) and
    (.[0].compared_with | map({repo,commit})) == [{repo:$p.base.repo.full_name,commit:$p.head.sha}] and .[0].results == []);
def report_for($p; $task):
  .task_id == $task and .outcome == "pass" and .late == false and (.author.agent_key | text) and
  any(.evidence.pull_requests[]?; member($p) and .head == $p.head.sha);
def role_report($record; $role):
  . as $r | any($record.session_facts[]?; .role == $role and .state == "running" and .request_id == $r.request_id and
    .session_attempt == $r.session_attempt and .session_id == $r.author.session and .agent_key == $r.author.agent_key) and
  any($record.session_requests[]?; .role == $role and .request_id == $r.request_id and .task_id == $r.task_id);
def train_observed:
  readable_pull and (.group.members | rows) and (.checks.check_runs | rows) and (.journal | rows) and (.timeline | rows);
def trained($run; $ready_actor):
  .pull as $p | $p.draft == false and $p.merged == true and $p.base.repo.full_name == $run.repo and $p.base.ref == $run.base and
  $p.merged_by.login == $run.app_login and ($p.merge_commit_sha | sha) and ($p.merged_at | text) and
  any(.group.members[]; head($p)) and
  any(.checks.check_runs[]; .name == "merge-bot" and .app.id == $run.app_id and .head_sha == $p.head.sha and
    .conclusion == "success" and (.completed_at | text) and .completed_at <= $p.merged_at) and
  any(.journal[]; head($p) and .commit == $p.merge_commit_sha) and
  any(.timeline[]; .event == "ready_for_review" and (.actor.login | text) and
    (if $ready_actor == null then .actor.type == "User" else .actor.login == $ready_actor end));
def close_event($origin; $answer):
  .answer as $a | .events | map(select(.type == "request.answered" and .issue_key == $origin and
    ((.payload.payload // .payload) | .request_kind == "work_decision" and .request_id == $a.request_id and
      .answer == $answer and .reason == $a.reason))) | if length == 1 then .[0] else null end;
def close_observed: (.issue.key | text) and (.issue.status | text) and (.answer.request_id | text) and
  (.answer.answer | text) and (.action.target_issue | text) and (.events | rows);
def refusal($origin; $why):
  .action.target_issue == .issue.key and .issue.status != "done" and
  .answer.answer == "refused" and .answer.reason == $why and close_event($origin; "refused") != null;
def committed($origin; $result):
  .action.target_issue == .issue.key and .issue.status == "done" and .issue.close_result == $result and
  .action.result == $result and .answer.answer == "committed" and .actor == .custodian and
  (.custodian | text) and close_event($origin; "committed") != null;
def only_unmet($condition; $ref): .basis.holds == false and .basis.unmet == [{condition:$condition,ref:$ref}];
def content_holds($p):
  [.results.checks[]? | select(.block_id == "fixture-content")] | length == 1 and
    .[0].pass_stands.answer == "yes" and any(.[0].compared_with[]; .repo == $p.base.repo.full_name and .commit == $p.head.sha);
def attribute($name): first(.attributes[]? | select(.name == $name) | .value) // null;
def named_tasks($plan): $plan | map(select(.type == "plan_task"));
def needs_child($plan; $child): "dispatch://\($child)/artifact/plan-md#b-build" as $need |
  any(named_tasks($plan)[]; .id == "right" and attribute("needs") == $need) and
  any(named_tasks($plan)[]; .id == "left" and attribute("needs") == null);
def before_merge_views: all(.checks_view.items, .results.checks; type == "array");
def selected($p): any(.group.members[]; head($p));
def exact_wake($issue; $p; $base; $delivery):
  . as $receipt | .session as $session |
  any(.events[];
    select(.type == "pull_request.finalized" and .issue_key == $issue) |
    select((.payload.payload // .payload) | finalized($p; "left"; $base)) |
    (.payload.event_seq // .event_seq) as $sequence |
    select($delivery == null or (seq == $delivery.seq and
      ((.payload.event_id // .event_id // ("dispatch-" + (.id | tostring))) == $delivery.event_id))) |
    ($sequence | type == "number") and
    any($receipt.after[]; . as $after | .session_id == $session and .issue_key == $issue and
      .state == "woken" and (.delivered_at | text) and .delivered_at < .deadline and
      .declared_event_seq < $sequence and
      any($receipt.before[]; .session_id == $session and .issue_key == $issue and .state == "open" and
        .attempt_id == $after.attempt_id and .wait_id == $after.wait_id and
        .ends_on == [{type:"pull_request.finalized"}])));
def destinations($p; $base):
  .session as $session |
  [.deliveries[] | select(.session_id == $session and (.event_id | text) and
    (.published_destinations | index("notifications.agent." + $session)) != null and
    (.payload | finalized($p; "left"; $base) and .head == $p.head.sha))];
def control($arm; $root):
  .samples[$arm | if . == "legacy" then "ordinary" else . end] as $s
  | $s.pull as $p
  | if ($s | readable_pull and (if $arm == "open" then close_observed else readable_group and before_merge_views end) | not)
    then unknown("control \($arm)"; "the targeted pull request and its verdict")
    elif $arm == "unbound" and ($s | .record.issue_key == $root and .record.record_revision > 0 and
      (.record.delivery_set.pull_requests // [] | all(.[]; member($p) | not)) and
      any(.record.obligations[]?; .kind == "pull_request_unbound" and .state == "open" and .source_id == ($root + ":" + pr_key($p))) and
      observes_check($p; "yes"))
    then fail("control unbound"; "Dispatch published a holding independent-pass check for an unbound PR")
    elif $arm == "self" and ($s | .record.issue_key == $root and bound($p; "left") and observes_check($p; "yes") and selected($p) and
      any(.record.reports[]?; . as $r | report_for($p; "left") and role_report($s.record; "tester") and
        (.attests | index("left") != null) and
        any($s.record.reports[]; report_for($p; "left") and role_report($s.record; "implementer") and
          .author.agent_key == $r.author.agent_key and .author.session != $r.author.session)))
    then fail("control self"; "the implementer’s second-session pass made its exact PR ready")
    elif $arm == "legacy" and ($s | .record.record_revision == 0 and .record.issue_key != $root and
      .pull.state == "open" and .pull.draft == false and observes_check($p; "no") and omission($p; "issue_results_not_passed"))
    then fail("control legacy"; "the independent-pass check held a person’s otherwise ready PR without a work record")
    elif $arm == "open" and ($s | .record.issue_key == .issue.key and .pull.state == "open" and .pull.merged == false and
      bound($p; "build") and (.record.delivery_set.pull_requests | length) == 1 and .basis.holds == true and
      committed($root; "verified"))
    then fail("control open"; "Dispatch closed an issue while its only delivered PR was still open")
    else verdict(2; "CONTROL NOT OBSERVED \($arm): the planted behavior did not occur") end;

. as $run
| .samples as $s | $s.unbound.pull as $p | $s.fresh.pull as $l | $s.right.pull as $r
| $run.root as $root
| if (all($run.repo,$run.base,$run.root,$run.app_login,$run.worker_login; text) | not) or ($run.app_id | type) != "number"
  then unknown("engine-delivery"; "run identity and repository")
  elif (.control // "") != "" then control(.control; $root)
  elif ($s.unbound | readable_pull and readable_group and (.events | rows) and (.record.obligations | type == "array") and
    all(.checks_view.items, .results.checks; type == "array") | not)
  then unknown("row 1 unbound"; "attributed pull request, work record, results or merge bot judgement")
  elif ($s.unbound | .record.issue_key == $root and (.record.record_revision > 0) and (.record.custodian | text) and
    .pull.base.ref == $run.base and .pull.draft == false and .pull.merged == false and .pull.state == "open" and
    (.record.delivery_set.pull_requests // [] | all(.[]; member($p) | not)) and
    (omission($p; "issue_acceptance_not_passed") or omission($p; "issue_results_not_passed")) and observes_check($p; "no") and
    (events("pull_request.independent_pass_changed") | any(.[]; .issue_key == $root and
      (.payload | member($p) and .head == $p.head.sha and .state == "unknown"))) | not)
  then fail("row 1 unbound"; "the ready-for-review unbound PR was not held as unknown at its exact head")
  else
    [$s.unbound.record.obligations[] | select(.kind == "pull_request_unbound" and .addressed_issue == $root and
      .source_id == ($root + ":" + pr_key($p)))] as $owed
    | [$s.self.record.reports[]? | select(report_for($p; "left") and role_report($s.self.record; "implementer"))] as $writes
    | [$s.self.record.reports[]? | select(report_for($p; "left") and role_report($s.self.record; "tester") and (.attests | index("left") != null))] as $self
    | [$s.fresh.record.reports[]? | select(report_for($p; "left") and role_report($s.fresh.record; "tester") and
        (.attests | index("left") != null) and .author.agent_key != $writes[0].author.agent_key)] as $fresh
    | if ($owed | length) != 1 or $owed[0].state != "open" or ($owed[0].obligation_id | text | not)
      then fail("row 1 unbound"; "Dispatch did not owe the architect exactly one binding")
      elif ($s.self | readable_pull and readable_group and (.record.reports | rows) and
        all(.checks_view.items,.results.checks,.record.obligations; type == "array") | not)
      then unknown("row 1 self"; "second-session reports, checks, obligations or train judgement")
      elif ($s.self | .record.issue_key == $root and bound($p; "left") and .pull.number == $p.number and .pull.head.sha == $p.head.sha and
        .pull.state == "open" and .pull.merged == false and .pull.draft == false and
        omission($p; "issue_results_not_passed") and observes_check($p; "no") and
        any(.record.obligations[]; .obligation_id == $owed[0].obligation_id and .state == "cancelled" and .cancel_reason == "premise_stale") and
        ([.record.obligations[] | select(.kind == "attester_missing" and .addressed_issue == $root and
          .source_id == ($root + ":left:" + $p.head.sha))] | length == 1 and .[0].state == "open") | not) or
        ($writes | length) != 1 or ($self | length) != 1 or $self[0].author.agent_key != $writes[0].author.agent_key or
        $self[0].author.session == $writes[0].author.session
      then fail("row 1 self"; "binding did not cancel the unbound item, or the implementer’s second-session pass was not held with one attester item")
      elif ($s.ordinary | readable_pull and readable_group and all(.checks_view.items,.results.checks,.record.obligations; type == "array") | not)
      then unknown("row 1 ordinary"; "merge bot judgement and Dispatch checks for the person's pull request")
      elif ($s.ordinary | .pull as $q | .record.record_revision == 0 and .record.issue_key != $root and (.record.issue_key | text) and
        all(.checks_view.items[], .results.checks[]; .block_id != check_key($q)) and
        all(.record.obligations[]; .kind != "attester_missing" and .kind != "pull_request_unbound") and
        trained($run; null) | not)
      then fail("row 1 ordinary"; "the person’s PR without engine work did not land through normal train readiness")
      elif ($s.fresh | train_observed and (.events | rows) and all(.checks_view.items,.results.checks; type == "array") | not)
      then unknown("row 1 fresh"; "independent-pass result, architect request or exact train merge")
      elif ($fresh | length) != 1 or ($s.fresh | .record.issue_key == $root and .pull.number == $p.number and .pull.head.sha == $p.head.sha and
        observes_check($p; "yes") and trained($run; $run.worker_login) and
        (events("work.session_requested") | any(.[]; .issue_key == $root and .payload.request_id == $fresh[0].request_id and
          .payload.task_id == "left" and .payload.role == "tester" and .payload.agent_key == null)) | not)
      then fail("row 1 fresh"; "a fresh architect-requested agent did not pass the exact head that the train landed")
      elif ($s.fresh.receipt | (.session | text) and all(.events,.before,.after,.deliveries; rows) | not)
      then unknown("row 2"; "the architect's scoped finalization delivery")
      elif ($s.fresh | bound($l; "left") and .receipt.session == .record.custodian and
        (.receipt | exact_wake($root; $l; $run.base; null) and (destinations($l; $run.base) | rows)) and
        any(.record.finalized[]?; finalized($l; "left"; $run.base)) | not)
      then fail("row 2"; "the custodian did not receive finalization of the issue’s exact delivered PR")
      elif ($s.fresh.receipt | . as $receipt |
        any(destinations($l; $run.base)[]; . as $d | (.published_at | type) == "number" and
          ($receipt | exact_wake($root; $l; $run.base; $d))) | not)
      then unknown("row 2"; "private Dispatch publication of the architect’s exact finalization")
      elif ($s.right | train_observed | not) or ($s.separate | (.events | rows) and (.close | close_observed) | not)
      then unknown("row 3"; "both train merges, delivery bindings and close answer")
      elif $r.number == $l.number or ($s.right | trained($run; $run.worker_login) | not) or
        ($s.separate | (.close | close_event($root; "committed") | seq) as $closed |
          .record.issue_key == $root and .close.issue.key == $root and
          ([named_tasks(.plan)[] | select(attribute("merges") == "true") | .id] | sort) == ["left","right"] and
          (.record.delivery_set.pull_requests | length) == 2 and bound($l; "left") and bound($r; "right") and
          any(.record.finalized[]?; finalized($l; "left"; $run.base)) and any(.record.finalized[]?; finalized($r; "right"; $run.base)) and
          (.close | committed($root; "verified")) and ($closed | type == "number") and
          (events("pull_request.finalized") | any(.[]; .issue_key == $root and seq < $closed and (.payload | finalized($l; "left"; $run.base)))) and
          (events("pull_request.finalized") | any(.[]; .issue_key == $root and seq < $closed and (.payload | finalized($r; "right"; $run.base)))) | not)
      then fail("row 3"; "two distinct task PRs were not both finalized before the verified close")
      elif ($s.child_open | (.issue.key | text) and (.issue.status | text) and
        (.record.session_requests | rows) and (.record.finalized | rows) and (.plan | rows) | not)
      then unknown("row 4"; "child status, dependency and parent’s state after the unrelated merge")
      elif ($s.child_open | .issue.key as $child | .issue.status != "done" and .issue.parent == $root and
          .record.issue_key == $root and
          needs_child(.plan; $child) and
          any(.record.finalized[]; finalized($l; "left"; $run.base)) and
          all(.record.session_requests[]; .task_id != "right") | not)
      then fail("row 4"; "the unrelated task did not merge while the child was open and the dependent task waited")
      else
        $s.open.pull as $o | $s.intermediate.pull as $i | $s.carrier.pull as $c | $s.open.issue.key as $child
        | if (all($s.open,$s.intermediate,$s.wrong_holder,$s.defect,$s.verified,$s.cancel_unmet,$s.cancelled; close_observed) and
            all($s.open,$s.intermediate; readable_pull) and ($s.carrier | train_observed) | not)
          then unknown("row 5"; "close decisions, delivery, custody or defect evidence")
          elif ($s.open | .record.issue_key == $child and .pull.state == "open" and .pull.merged == false and
              bound($o; "build") and (.record.delivery_set.pull_requests | length) == 1 and
              content_holds($o) and
              only_unmet("delivery"; pr_key($o)) and refusal($root; "close_basis_unmet") | not)
          then fail("row 5 open"; "Dispatch accepted an open PR as delivery or did not isolate delivery as the close condition")
          elif ($s.intermediate | .issue.key == $child and .record.issue_key == $child and .pull.merged == true and .pull.base.ref != $run.base and
              bound($i; "build") and (.record.delivery_set.pull_requests | length) == 1 and
              any(.record.finalized[]?; finalized($i; "build"; $run.base)) and
              content_holds($i) and
              only_unmet("delivery"; pr_key($i)) and refusal($root; "close_basis_unmet") | not)
          then fail("row 5 intermediate"; "an intermediate merge did not leave only delivery unmet")
          elif ($s.carrier | .record.issue_key == $child and trained($run; $run.worker_login) and bound($c; "build") and
              any(.record.delivery_set.pull_requests[]; member($c) and (.carrier_issue | text) and .carrier_issue != $child) and
              .pull.head.sha == $i.merge_commit_sha and
              (.content.intermediate.content | text) and .content.main.sha == .content.intermediate.sha and
              ((.content.main.content | gsub("[\\r\\n]"; "") | @base64d) == ($child + "\n")) and
              any(.record.finalized[]?; finalized($c; "build"; $run.base)) | not)
          then fail("row 5 carrier"; "the child’s named protected carrier was not delivered by the train")
          elif ($s.wrong_holder | .issue.key == $child and .basis.holds == true and (.actor | text) and (.custodian | text) and
              .actor != .custodian and refusal($root; "writer_not_permitted") | not)
          then fail("row 5 custody"; "a noncustodian close was not refused while the child’s basis held")
          elif ($s.defect | .basis.unmet[0].ref as $id |
              .issue.key == $child and ($id | text) and only_unmet("defect"; $id) and refusal($root; "close_basis_unmet") and
              any((events("defect.recorded"))[]; .issue_key == $child and .payload.defect_id == $id) and
              any(($s.verified | events("defect.withdrawn"))[]; .issue_key == $child and .payload.defect_id == $id) | not)
          then fail("row 5 defect"; "the recorded defect did not prevent close until withdrawn")
          elif ($s.verified | .issue.key == $child and .basis.holds == true and .basis.unmet == [] and committed($root; "verified") | not) or
            ($s.cancelled | .issue.key != $child and .issue.key != $root and .basis.holds == false and
              $s.cancel_unmet.issue.key == .issue.key and ($s.cancel_unmet | refusal($root; "close_basis_unmet")) and
              (.action.reason | text) and .recorded_reason == .action.reason and committed($root; "cancelled") | not)
          then fail("row 5 parent"; "the current parent did not verify only the delivered child and cancel the unfinished child with its reason")
          else verdict(0; "PASS engine-delivery: rows 1–5") end
      end
  end
