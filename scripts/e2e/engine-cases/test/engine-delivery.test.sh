#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/engine-delivery.XXXXXXXX")
trap 'rm -r "$work"' EXIT
judge() { bash "$root/engine-cases.sh" engine-delivery --judge "$@"; }
check() {
  local wanted=$1 message=$2 got=0 output
  shift 2
  output=$(judge "$@" 2>&1) || got=$?
  if [[ $got != "$wanted" || $output != *"$message"* ]]; then
    printf 'expected exit %s (%s), got %s: %s\n' "$wanted" "$message" "$got" "$output" >&2
    return 1
  fi
  printf '%s\n' "$output"
}

(
  root=$(cd "$root/../.." && pwd)
  . "$root/scripts/e2e/lib/rig-services.sh"
  . "$root/scripts/e2e/lib/engine-delivery-case.sh"
  work=$work/config
  mkdir "$work"
  train_base=main project=RIG state=$work/state pin=fixture
  port_daemon=50001 port_listener=50002 port_nats=50003 port_dispatch=50004
  pg_url=postgres://fixture listener_host=127.0.0.1 nats_host=127.0.0.1
  train_case_setup() { :; }
  check_admission_cap() {
    local wanted=$1 actual
    actual=$(scratch_legion_config | jq -Rsc '
      split("\n") | map(select(startswith("admission_cap: ")) | split(": ")[1] | tonumber)')
    if [[ $actual != "[$wanted]" ]]; then
      printf 'expected one admission_cap of %s, got %s\n' "$wanted" "$actual" >&2
      return 1
    fi
  }
  unset rig_admission_cap
  check_admission_cap 1
  engine_delivery_setup
  check_admission_cap 2
  printf 'PASS engine-delivery config: two admission slots; rig default: one\n'
)

jq -n '
  def repo: "example/train";
  def sha($c): $c * 40;
  def pr($n; $head): {number:$n, state:"open", draft:false, head:{sha:sha($head)}, base:{repo:{full_name:repo},ref:"main"},merged:false};
  def merged($pr; $commit): $pr + {state:"closed",merged:true,merged_by:{login:"train[bot]"},merge_commit_sha:sha($commit),merged_at:"2026-01-01T00:00:10Z"};
  def omission($pr): {number:$pr.number,head:$pr.head.sha,reason:"issue_results_not_passed",check:("independent_pass:" + repo + "#" + ($pr.number|tostring))};
  def check($pr; $answer): {block_id:omission($pr).check,when:"before_merge",pass_stands:{answer:$answer,reason:(if $answer == "no" then "no_result" else "" end)},compared_with:[{repo:repo,commit:$pr.head.sha}],results:[]};
  def report($agent; $session; $request; $role; $pr): {task_id:"left",request_id:$request,session_attempt:($request+"-attempt"),work_round:1,outcome:"pass",late:false,attests:(if $role == "tester" then ["left"] else [] end),author:{agent_key:$agent,session:$session},evidence:{pull_requests:[{repo:repo,number:$pr.number,head:$pr.head.sha}]}};
  def req($id; $agent; $role): {task_id:"left",request_id:$id,role:$role,agent_key:$agent,current_attempt:($id+"-attempt")};
  def fact($r; $role): {request_id:$r.request_id,session_attempt:$r.session_attempt,agent_key:$r.author.agent_key,session_id:$r.author.session,state:"running",role:$role};
  def member($pr; $task; $carrier): {repo:repo,number:$pr.number,task_id:$task,carrier_issue:$carrier};
  def delivery($pr; $task; $carrier): member($pr;$task;$carrier) + {outcome:"merged",merged_commit:$pr.merge_commit_sha,base_ref:$pr.base.ref,protected_base:($pr.base.ref == "main"),in_delivery_set:true};
  def train($pr): {pull:$pr, group:{members:[{number:$pr.number,head:$pr.head.sha}],left_out:[]}, checks:{check_runs:[{name:"merge-bot",head_sha:$pr.head.sha,app:{id:5341240},conclusion:"success",completed_at:"2026-01-01T00:00:09Z"}]},journal:[{number:$pr.number,head:$pr.head.sha,commit:$pr.merge_commit_sha}],timeline:[{event:"ready_for_review",actor:{login:"worker[bot]"}}]};
  def event($id; $type; $issue; $p): {id:($id + 40),seq:$id,event_seq:$id,issue_key:$issue,type:$type,payload:$p};
  def plan: [{type:"plan_task",id:"left",attributes:[{name:"merges",value:"true"}]},
             {type:"plan_task",id:"right",attributes:[{name:"merges",value:"true"},{name:"needs",value:"dispatch://RIG-2/artifact/plan-md#b-build"}]}];
  def content_check($p): {checks:[check($p;"yes") | .block_id = "fixture-content"]};
  def selected: {selected_tasks:[{task_id:"left",merges:true,needs:[]},
    {task_id:"right",merges:true,needs:[{issue_key:"RIG-2",task_id:"build"}]}]};
  def wait($state): {session_id:"architect",issue_key:"RIG-1",attempt_id:"architect-attempt",wait_id:"wait",declared_event_seq:3,
    state:$state,deadline:"2026-01-01T00:01:00Z",delivered_at:"2026-01-01T00:00:10Z",ends_on:[{type:"pull_request.finalized"}]};
  def close($id; $origin; $target; $answer; $why; $result; $actor; $basis):
    {issue:{key:$target,status:(if $answer == "committed" then "done" else "in_progress" end),close_result:$result},
     basis:$basis, action:{target_issue:$target,result:(if $result == "cancelled" then $result else "verified" end),reason:(if $result == "cancelled" then "fixture cancellation" else null end)},
     actor:$actor, custodian:"architect", answer:{request_id:("close-"+($id|tostring)),answer:$answer,reason:$why},
     events:[event($id;"request.answered";$origin;{request_id:("close-"+($id|tostring)),request_kind:"work_decision",answer:$answer,reason:$why})]};
  def unmet($condition; $ref): {holds:false,unmet:[{$condition,$ref}]};
  def holds: {holds:true,unmet:[]};
  pr(11;"a") as $left | pr(12;"b") as $right | (merged($left;"c")) as $l | (merged($right;"d")) as $r |
  pr(15;"e") as $child | (merged(pr(16;"a");"e")) as $carrier | (merged($child;"a") | .base.ref = "legion/other") as $intermediate |
  report("writer";"writer-session";"write";"implementer";$left) as $write |
  report("writer";"second-session";"same";"tester";$left) as $same |
  report("new-key";"tester-session";"new";"tester";$left) as $fresh |
  {repo:repo,base:"main",app_id:5341240,app_login:"train[bot]",worker_login:"worker[bot]",root:"RIG-1",
   samples:{
    unbound:{pull:$left,record:{issue_key:"RIG-1",custodian:"architect",record_revision:1,delivery_set:null,obligations:[{obligation_id:"unbound",kind:"pull_request_unbound",source_id:"RIG-1:example/train#11",addressed_issue:"RIG-1",state:"open"}]},group:{left_out:[omission($left)],members:[]},checks_view:{items:[check($left;"no")]},results:{checks:[check($left;"no")]},events:[event(1;"pull_request.independent_pass_changed";"RIG-1";{repo:repo,number:11,head:$left.head.sha,state:"unknown"})]},
    ordinary: (train(merged(pr(13;"e");"f")) | .timeline = [{event:"ready_for_review",actor:{login:"person",type:"User"}}] | . + {record:{issue_key:"RIG-4",record_revision:0,obligations:[]},checks_view:{items:[]},results:{checks:[]}}),
    self:{pull:$left,group:{left_out:[omission($left)],members:[]},checks_view:{items:[check($left;"no")]},results:{checks:[check($left;"no")]},record:{issue_key:"RIG-1",delivery_set:{pull_requests:[member($left;"left";"RIG-1")]},reports:[$write,$same],session_requests:[req("write";"writer";"implementer"),req("same";"writer";"tester")],session_facts:[fact($write;"implementer"),fact($same;"tester")],obligations:[{obligation_id:"unbound",kind:"pull_request_unbound",source_id:"RIG-1:example/train#11",addressed_issue:"RIG-1",state:"cancelled",cancel_reason:"premise_stale"},{obligation_id:"attester",kind:"attester_missing",source_id:("RIG-1:left:"+$left.head.sha),addressed_issue:"RIG-1",state:"open"}]}},
    fresh:(train($l) + {checks_view:{items:[check($left;"yes")]},results:{checks:[check($left;"yes")]}, record:{issue_key:"RIG-1",custodian:"architect",delivery_set:{pull_requests:[member($left;"left";"RIG-1")]},reports:[$write,$same,$fresh],session_requests:[req("write";"writer";"implementer"),req("same";"writer";"tester"),req("new";"new-key";"tester")],session_facts:[fact($write;"implementer"),fact($same;"tester"),fact($fresh;"tester")],finalized:[delivery($l;"left";"RIG-1")]},events:[event(3;"work.session_requested";"RIG-1";{request_id:"new",task_id:"left",role:"tester",agent_key:null})],receipt:{session:"architect",events:[event(4;"pull_request.finalized";"RIG-1";delivery($l;"left";"RIG-1"))],before:[wait("open")],after:[wait("woken")]}}),
    right:train($r),
    separate:{plan:plan,record:{issue_key:"RIG-1",delivery_set:{pull_requests:[member($left;"left";"RIG-1"),member($right;"right";"RIG-1")]},finalized:[delivery($l;"left";"RIG-1"),delivery($r;"right";"RIG-1")]},events:[event(4;"pull_request.finalized";"RIG-1";delivery($l;"left";"RIG-1")),event(8;"pull_request.finalized";"RIG-1";delivery($r;"right";"RIG-1"))],close:close(9;"RIG-1";"RIG-1";"committed";null;"verified";"architect";holds)},
    child_open:{issue:{key:"RIG-2",parent:"RIG-1",status:"in_progress"},record:{issue_key:"RIG-1",session_requests:[req("write";"writer";"implementer")],finalized:[delivery($l;"left";"RIG-1")]},plan:plan},
    open:(close(5;"RIG-1";"RIG-2";"refused";"close_basis_unmet";null;"architect";unmet("delivery";"example/train#15")) + {pull:$child,results:content_check($child),record:{issue_key:"RIG-2",delivery_set:{pull_requests:[member($child;"build";"RIG-2")]}}}),
    intermediate:(close(6;"RIG-1";"RIG-2";"refused";"close_basis_unmet";null;"architect";unmet("delivery";"example/train#15")) + {pull:$intermediate,results:content_check($intermediate),record:{issue_key:"RIG-2",delivery_set:{pull_requests:[member($child;"build";"RIG-2")]},finalized:[delivery($intermediate;"build";"RIG-2")]}}),
    wrong_holder:close(7;"RIG-1";"RIG-2";"refused";"writer_not_permitted";null;"outsider";holds),
    defect:(close(7;"RIG-1";"RIG-2";"refused";"close_basis_unmet";null;"architect";unmet("defect";"defect-1")) | .events += [event(6;"defect.recorded";"RIG-2";{defect_id:"defect-1"})]),
    carrier:(train($carrier) + {record:{issue_key:"RIG-2",delivery_set:{pull_requests:[member($carrier;"build";"RIG-3")]},finalized:[delivery($carrier;"build";"RIG-3")]},
      content:("RIG-2\n" | @base64 | {main:{content:.,sha:sha("c")},intermediate:{content:.,sha:sha("c")}})}),
    verified:(close(8;"RIG-1";"RIG-2";"committed";null;"verified";"architect";holds) | .events += [event(7;"defect.withdrawn";"RIG-2";{defect_id:"defect-1"})]),
    cancel_unmet:close(7;"RIG-1";"RIG-5";"refused";"close_basis_unmet";null;"architect";unmet("delivery_set";"RIG-5")),
    cancelled:(close(8;"RIG-1";"RIG-5";"committed";null;"cancelled";"architect";unmet("delivery_set";"RIG-5")) | .recorded_reason = "fixture cancellation")}}
  | .samples.fresh.receipt.deliveries = [{seq:4,event_id:"dispatch-44",session_id:"architect",
      published_destinations:["notifications.agent.architect"],published_at:10,
      payload:(delivery($l;"left";"RIG-1") + {head:$l.head.sha})}]
  | (.samples.separate.record,.samples.child_open.record).plan = selected
' >"$work/green.json"

mutate() { jq "$1" "$work/green.json" >"$work/control.json"; }
mutate '.samples.unbound.group |= {left_out:[],members:[{number:11,head:("a"*40)}]}'
check 1 'FAIL row 1 unbound:' "$work/control.json"
mutate '.samples.self.checks_view.items[0].pass_stands.answer = "yes"'
check 1 'FAIL row 1 self:' "$work/control.json"
mutate '.samples.ordinary.pull |= (.merged=false | .state="open")'
check 1 'FAIL row 1 ordinary:' "$work/control.json"
mutate '.samples.fresh.receipt.session = "another-architect"'
check 1 'FAIL row 2:' "$work/control.json"
mutate '.samples.fresh.receipt.deliveries[0].published_destinations = ["notifications.dispatch.issue.RIG-1"]'
check 1 'FAIL row 2:' "$work/control.json"
mutate '.samples.fresh.receipt.deliveries[0].event_id = "dispatch-45"'
check 3 'UNKNOWN row 2:' "$work/control.json"
mutate '.samples.separate.close.events[0].seq = 7'
check 1 'FAIL row 3:' "$work/control.json"
mutate '.samples.child_open.record.session_requests += [{task_id:"right",role:"implementer"}]'
check 1 'FAIL row 4:' "$work/control.json"
mutate '.samples.open.answer.answer = "committed"'
check 1 'FAIL row 5 open:' "$work/control.json"
mutate '.samples.defect.basis.unmet[0].ref = "other-defect"'
check 1 'FAIL row 5 defect:' "$work/control.json"
mutate '.samples.fresh.receipt.events = []'
check 3 'UNKNOWN row 2:' "$work/control.json"
mutate '.control = "unbound" | (.samples.unbound.checks_view.items[],.samples.unbound.results.checks[]).pass_stands.answer = "yes"'
check 1 'FAIL control unbound:' "$work/control.json"
mutate '.control = "self" | (.samples.self.checks_view.items[],.samples.self.results.checks[]).pass_stands.answer = "yes" |
  .samples.self.group = {left_out:[],members:[{number:11,head:("a"*40)}]}'
check 1 'FAIL control self:' "$work/control.json"
mutate '.control = "legacy" | .samples.ordinary |= (.pull.merged = false | .pull.state = "open" | .group.left_out = [.group.members[0] + {reason:"issue_results_not_passed"}] | .group.members = [] |
  .checks_view.items = [{block_id:"independent_pass:example/train#13",when:"before_merge",pass_stands:{answer:"no",reason:"no_result"},compared_with:[{repo:"example/train",commit:("e"*40)}],results:[]}] | .results.checks = .checks_view.items)'
check 1 'FAIL control legacy:' "$work/control.json"
mutate '.control = "open" | .samples.open |= (.issue.status = "done" | .issue.close_result = "verified" | .basis = {holds:true,unmet:[]} |
  .answer.answer = "committed" | .answer.reason = null | .events[0].payload.answer = "committed" | .events[0].payload.reason = null)'
check 1 'FAIL control open:' "$work/control.json"
for arm in unbound self legacy open; do
  mutate ".control = \"$arm\""
  check 2 "CONTROL NOT OBSERVED $arm:" "$work/control.json"
done
printf '{}\n' >"$work/empty.json"
check 3 'UNKNOWN engine-delivery:' "$work/empty.json"
check 0 'PASS engine-delivery: rows 1–5' "$work/green.json"
mutate 'del(.samples.fresh.receipt.before, .samples.fresh.receipt.after)'
check 0 'PASS engine-delivery: rows 1–5' "$work/control.json"
mutate '.samples.child_open.record.plan.selected_tasks[1].needs = []'
check 1 'FAIL row 4:' "$work/control.json"

(
  root=$(cd "$root/../.." && pwd)
  . "$root/scripts/e2e/lib/engine-delivery-case.sh"
  delivery=$work/capture
  mkdir "$delivery"
  repo=example/train train_base=main parent=RIG-1 train_app_login='train[bot]' implement_app_login='worker[bot]' train_app_id=5341240
  jq -c '.samples | to_entries[]' "$work/green.json" |
    while IFS= read -r entry; do
      label=$(jq -er .key <<<"$entry")
      jq -e .value <<<"$entry" >"$delivery/$label.json"
    done
  printf '{}\n' >"$delivery/unrelated.json"
  mutate '.samples |= {unbound} | (.samples.unbound.checks_view.items[], .samples.unbound.results.checks[]).pass_stands.answer = "yes"'
  jq -e .samples.unbound "$work/control.json" >"$delivery/unbound.json"
  delivery_emit unbound
  grep -Fqx 'FAIL control unbound: Dispatch published a holding independent-pass check for an unbound PR' "$delivery/judge.txt"
  jq -e .samples.unbound "$work/green.json" >"$delivery/unbound.json"
  delivery_emit
  jq -e '(.samples | has("unrelated") | not) and (.samples | length == 15)' "$delivery/observations.json" >/dev/null
)
