# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154
harness_talk='
  def model_run($run): $run | IN("model-call-hangs", "slow-model");
  def child_run($run): $run | IN("subagent-hangs", "slow-subagent");
  def named_call($tool): .kind == "call" and .name == $tool and (.text | contains("agent-restart-call"));
  def tool_result($id): first(.[] | select(.kind == "result" and .id == $id)) // null;
  def command_start($id): first(.[] | select(.kind == "tool_started" and .id == $id)) // null;
  def began_command($id): command_start($id).at;
  def follows($event): if .seq != null and $event.seq != null then .seq > $event.seq else .at > $event.at end;
  def open_command($id): command_start($id) != null and tool_result($id) == null;
  def belongs_to($registration):
    .executor == $registration.id and .executorIncarnation == $registration.incarnation and
    .at != null and (.at * 1000 | floor) >= ($registration.registeredAt * 1000 | floor);
  def replacement_work($id; $before; $after):
    . as $log | command_start($id) as $original | tool_result($id) as $interrupted |
    $before.pod != null and $after.pod != null and $before.pod != $after.pod and
    $before.incarnation != null and $after.incarnation != null and $before.incarnation != $after.incarnation and
    ($original | belongs_to($before)) and $interrupted != null and
    any(.[]; select(.kind == "tool_started" and belongs_to($after) and follows($interrupted)) as $start |
      any($log[]; named_call("bash") and .id == $start.id) and
      ($log | tool_result($start.id) | .status == "ok" and follows($start) and
        ((.text // "") | split("\n") | index("agent-restart-pod \($after.name)") != null)));
  def harness_call($run):
    . as $log |
    (first(to_entries[] | select(.value |
      if model_run($run) then .kind == "result" and .status == "ok" and (.text | contains("agent-restart-ready-42"))
      elif child_run($run) then named_call("task")
      else named_call("bash") end)) // null) as $mark |
    if $mark == null then null
    else $mark.value as $call | .[$mark.key + 1:] as $later |
      if model_run($run) then
        (first($later[] | select(.kind == "model_error" or acts)) // null) as $end |
        {began: $call.at, ended: $end.at, readinessCall: $call.id,
         status: (if $end == null then null elif $end.kind == "model_error" then "model_error" else "ok" end),
         detail: $end.text, went_on: ($end != null and any($later[]; follows($end) and acts))}
      elif child_run($run) then
        ($later | tool_result($call.id)) as $result |
        ((try ($result.text | capture("^Started the subagent (?<id>[0-9a-f-]{36})").id) catch null) // null) as $child |
        (if $child == null then null else first($later[] | select(.source == "child_end" and .child == $child)) // null end) as $end |
        {began: $call.at, ended: $end.at, started: $result.at, child: $child,
         status: (if $result.status != "ok" then $result.status elif $child == null then "missing_child" elif $end != null then "child_end" else null end),
         detail: $end.text, went_on: ($end != null and any($later[]; follows($end) and acts))}
      else
        ($later | tool_result($call.id)) as $result |
        {began: ($log | began_command($call.id)), ended: $result.at, status: $result.status,
         deadline: ($call.text | fromjson | .timeout // 300),
         went_on: ($result != null and any($later[]; follows($result) and acts))}
      end
    end;'

harness_hung_reading() {
  jq -n --arg run "$1" --arg role "$2" --arg issue "$3" --argjson down "${down_at:-null}" --argjson up "${up_at:-null}" --argjson met "${met:-null}" \
    --argjson metAt "${met_at:-null}" --arg metTool "${met_tool:-}" \
    --slurpfile talk "$4/conversation.json" --slurpfile work "$4/work.json" --slurpfile agents "$4/agents.json" \
    --slurpfile before "$4/before.json" --slurpfile child "$4/child.json" "$talk$harness_talk"'
    ($before[0].conversation) as $session |
    {call: ($talk[0] | map(select(.session == $session)) | harness_call($run)),
      childCall: ($child[0] | harness_call("tool-call-hangs")),
      down: $down, up: $up, met: $met, metAt: $metAt, metTool: $metTool, before: $before[0],
      after: {task: task($work[0]; $role; $issue), conversation: agent($agents[0]; $role).conversation}}'
}

harness_hung_judge='
  def wrong($run):
    {"tool-call-hangs": 120, "daemon-down": 120, "architect-hangs": 120, "model-call-hangs": 600,
     "slow-model": 180, "own-deadline": 305, "subagent-hangs": 480, "slow-subagent": 305}[$run] as $minimum |
    (if model_run($run) then (if $run == "slow-model" then "ok" else "model_error" end)
     elif child_run($run) then "child_end" elif $run == "own-deadline" then "ok" else "timeout" end) as $status |
    if .call.began == null then "UNKNOWN no durable start of the expected call"
    elif any(.before.task, .before.conversation; (. // "") == "") then "UNKNOWN the work of the agent before the call is missing"
    elif model_run($run) and (.met != 1 or .metAt == null) then "UNKNOWN the model fault has no single observed request"
    elif model_run($run) and (.metTool == "" or .metTool != .call.readinessCall)
      then "UNKNOWN the fault lacks the readiness tool call of the selected session"
    elif model_run($run) and (.metAt < .call.began - 2 or .metAt > .call.began + 60)
      then "UNKNOWN the model fault did not meet the request after the readiness marker"
    elif $run == "daemon-down" and (.down == null or .up == null or .down <= .call.began or .up <= .down)
      then "UNKNOWN the daemon was not down after the call began"
    else
      (if model_run($run) then .metAt else .call.began end) as $began |
      (if .after != .before then "the agent did not go on with the same task in the same conversation" else empty end),
      (if .call.status != $status or .call.ended == null then "the call ended as \(.call.status), expected \($status)"
       elif $run == "own-deadline" and .call.ended - $began <= 300 then "the call did not run beyond the default 300-second deadline"
       elif .call.ended - $began < $minimum - 5 then "the call ended before \($minimum) seconds"
       elif .call.ended - $began > $minimum + (if child_run($run) then 180 else 60 end) then "the call exceeded the expected bound of \($minimum) seconds"
       else empty end),
      (if $run == "model-call-hangs" and ((.call.detail // "") | test("timed? ?out|timeout|deadline exceeded"; "i") | not)
        then "the model failure does not give a deadline" else empty end),
      (if $run == "daemon-down" and .call.ended != null and (.call.ended < .down or .call.ended > .up)
        then "the deadline did not end the call while the daemon was down" else empty end),
      (if child_run($run) and (.call.started == null or .call.started - .call.began > 15)
        then "the parent did not get the child session ID promptly" else empty end),
      (if child_run($run) and .childCall.began == null then "UNKNOWN no durable start of the subagent command"
       elif child_run($run) and (.childCall.status != (if $run == "subagent-hangs" then "timeout" else "ok" end) or
           .childCall.ended == null or .childCall.ended > .call.ended or .childCall.ended - .childCall.began < $minimum - 5 or
           .childCall.deadline != (if $run == "subagent-hangs" then 480 else 360 end))
         then "the subagent command did not end with the expected outcome and deadline"
       else empty end),
      (if .call.deadline != null and .call.deadline != (if $run == "own-deadline" then 360 else 120 end)
        then "the tool was given the wrong deadline" else empty end),
      (if .call.went_on != true then "the session did nothing after the observed end" else empty end)
    end;'

judge_harness_hung() {
  jq -rs --arg run "$1" "$talk$harness_talk$harness_hung_judge"'
    if length == 1 and (.[0] | type) == "object" then .[0] | wrong($run)
    else "UNKNOWN expected one Go harness observation" end' "$2"
}

self_test_harness_hung() {
  jq -rn "$talk$harness_talk$harness_hung_judge"'
    def command_log:
      [{kind: "call", name: "bash", id: "b", at: 999, text: "{\"command\":\": agent-restart-call; sleep 3600\",\"timeout\":120}"},
       {kind: "tool_started", id: "b", at: 1000},
       {kind: "result", id: "unrelated", at: 1010, status: "timeout"},
       {kind: "result", id: "b", at: 1120, status: "timeout"},
       {kind: "call", name: "bash", id: "next", at: 1121}];
    def child_log:
      "00000000-0000-4000-8000-000000000001" as $child |
      [{kind: "call", name: "task", id: "c", at: 1000, text: "agent-restart-call"},
       {kind: "result", id: "c", at: 1001, status: "ok", text: "Started the subagent \($child) (agent tester)."},
       {kind: "message", source: "dispatch", at: 1002, text: "The subagent \($child) ended agent-restart-child-timeout"},
       {kind: "message", source: "child_end", at: 1100, text: "The subagent other ended agent-restart-child-timeout"},
       {kind: "message", source: "child_end", child: $child, at: 1485, text: "The subagent \($child) ended agent-restart-child-timeout"},
       {kind: "answer", at: 1486, text: "continued"}];
    def model_log:
      [{kind: "result", id: "ready", at: 1000, status: "ok", text: "agent-restart-ready-42"},
       {kind: "model_error", at: 1600, text: "context deadline exceeded"},
       {kind: "answer", at: 1601, text: "continued"}];
    def check($run; $want):
      (harness_call($run)) as $call | {call: $call, before: {task: "T", conversation: "C"}, after: {task: "T", conversation: "C"},
        down: 1020, up: 1150, met: 1, metAt: 1000, metTool: "ready", childCall: {began: 1002, ended: 1482, status: "timeout", deadline: 480}} |
      [wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \($want), got \(.)";
    def recovery:
      [{kind: "tool_started", id: "old", executor: "a", executorIncarnation: "first", at: 100},
       {kind: "result", id: "old", status: "cancelled", at: 110},
       {kind: "call", id: "new", name: "bash", text: "agent-restart-call", at: 120},
       {kind: "tool_started", id: "new", executor: "a", executorIncarnation: "second", at: 121},
       {kind: "result", id: "new", status: "ok", text: "agent-restart-pod new-pod\n125\n", at: 125}];
    def replacement_check($want; change):
      {pod: "old-pod", id: "a", incarnation: "first", registeredAt: 90} as $before |
      {pod: "new-pod", name: "new-pod", id: "a", incarnation: "second", registeredAt: 120} as $after |
      recovery | change | replacement_work("old"; $before; $after) |
      select(. != $want) | "Go replacement proof was \(.) and should be \($want)";
    replacement_check(true; .),
    replacement_check(false; del(.[4])),
    replacement_check(false; .[4].status = "not_started"),
    replacement_check(false; .[4].text = "agent-restart-pod old-pod"),
    replacement_check(false; .[3].executorIncarnation = "first"),
    replacement_check(false; del(.[3].executorIncarnation)),
    replacement_check(false; .[3].executor = "other"),
    replacement_check(false; .[3].at = 119),
    (command_log | check("daemon-down"; "")),
    (command_log | .[3].status = "not_started" | check("daemon-down"; "expected timeout")),
    (command_log | del(.[1]) | check("tool-call-hangs"; "no durable start")),
    (command_log | .[3].at = 1160 | .[4].at = 1161 | check("daemon-down"; "while the daemon was down")),
    (command_log | .[3].at = 1005 | check("architect-hangs"; "before 120")),
    (child_log | check("subagent-hangs"; "")),
    (child_log | del(.[4]) | check("subagent-hangs"; "expected child_end")),
    (child_log | .[1].text = "Not a session ID" | check("subagent-hangs"; "missing_child")),
    (model_log | check("model-call-hangs"; "")),
    (model_log | .[1].text = "authentication failed" | check("model-call-hangs"; "does not give a deadline"))'
}
