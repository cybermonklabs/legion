# shellcheck shell=bash

kinds='sandbox sandbox-paused launcher-lock silent-node silent-node-restart create-refused old-pod-stays'
kind_faulty='' thawed_at=''

kind_fault() {
  local script=faults.sh
  [[ $1 != microvm-* ]] || script=microvm-fault.sh
  bash "$root/scripts/e2e/kind-case/$script" "$@"
}

kind_reading() {
  frozen_reading paused "$2" | jq --arg run "$1" --slurpfile pod "$2/pod-before.json" --slurpfile looks "$2/looks.jsonl" \
    --slurpfile node "$2/node.jsonl" --slurpfile talk "$2/conversation.json" --slurpfile setting "$2/setting.json" \
    --argjson thawed "${thawed_at:-null}" --argjson order "${order_at:-null}" --arg issue "$3" "$talk"'
    . as $base | $base.before.pod as $old |
    (if $order != null then $order elif $run == "launcher-lock" then $base.ending else null end) as $again |
    (if $again != null then
      ([$talk[0] | to_entries[] | select(.value | .at > $again and acts) | .key] | first) as $next |
      .goes_on = ($next != null) |
      .prompts = [$talk[0][:$next // ($talk[0] | length)][] | select(.at > $again and said) | .text] |
      ([$talk[0][] | select(.at <= $again)] | commands | last) as $last |
      .calls = [$talk[0][] | select($last != null and .kind == "result" and .id == $last.id) | .name //= $last.name | {broken: broken}]
    else . end) |
    ([$looks[] | select(.at > $base.from)]) as $after |
    . + {run: $run, issue: $issue, name: $pod[0].name, node: $pod[0].node, limit: ($setting[0].launch_failure_limit // 3),
      stays: ($after != [] and any($after[-1].pods[]; .uid == $old)),
      gone: ([$after[] | select(all(.pods[]; .uid != $old)) | .at] | first),
      other: any($after[]; any(.pods[]; .uid != $old)), thawed: $thawed, order: $order,
      early: any($after[]; .at <= ($order // .at) and any(.pods[]; .uid != $old)),
      fresh: ([$after[] | select($order != null and .at > $order and any(.pods[]; .uid != $old)) | .at] | first),
      marked: ([$after[] | select(any(.pods[]; .uid == $old and .ready == false)) | .at] | first),
      silent: ([$node[] | select(.at >= $base.from and .renewed != null) | .at - .renewed] | max),
      notready: ([$node[] | select(.at >= $base.from and .ready != null and .ready != "True") | .at - .since] | max)}'
}

kind_judge='
  def controller: [.told[] | select(startswith("controller: "))];
  def others: [.told[] | select(startswith("controller: ") | not)];
  def missing:
    (if any(.before.pod, .before.task, .before.conversation; . == null) then "UNKNOWN the agent before the fault is missing" else empty end),
    (if .from == null then "UNKNOWN the fault did not begin" else empty end);
  def unseen:
    (if (.unseen // 61) > 60 then "UNKNOWN nobody looked at the pod for \(.unseen // "any") seconds" else empty end),
    (if .messages == 0 then "UNKNOWN nobody saw a message about the issue" else empty end),
    (if [.told, .wrote | type] != ["array", "array"] then "UNKNOWN who was told is missing" else empty end);
  def running: if .call.began == null or .call.began > .from or (.call.answered // .from) < .from
    then "UNKNOWN no call of the agent ran when the fault began" else empty end;
  def probed: if .probe == null then "the pod has no readiness probe"
    elif .probe != {period: 10, failures: 30} then "the probe asks every \(.probe.period) seconds and gives up after \(.probe.failures) failures, want 10 and 30" else empty end;
  def kept(names): . as $r | names | select($r.after[.] != $r.before[.]) | "the \(.) of the agent was \($r.before[.]) and is \($r.after[.])";
  def notice: . as $r | (controller | first // "") as $text |
    if (controller | length) == 0 then "the controller was not told"
    elif (controller | length) > 1 then "the controller was told \(controller | length) times" else
      (if $text | contains($r.issue) | not then "the notice does not name the issue \($r.issue)" else empty end),
      (if $text | contains($r.name) | not then "the notice does not name the pod \($r.name)" else empty end),
      (if $r.run == "create-refused" then (if $text | test("Node: [^. ]") then empty else "the notice names no node" end)
        elif $text | contains("Node: \($r.node).") | not then "the notice does not name the node \($r.node)" else empty end),
      (if $text | test("failed \($r.limit) times in a row") | not then "the notice does not say that the pod failed \($r.limit) times in a row" else empty end),
      (if $text | test("The last error: (?!none)\\S") then empty else "the notice has no last error" end)
    end;
  def went_on: . as $r |
    (if $r.died // "" | contains("the launcher of pod \($r.name) on node \($r.node) did not answer, so the daemon ended the pod") | not
      then "the record of the agent does not say that the launcher did not answer: \($r.died)" else empty end),
    (if $r.after.pod == null or $r.after.pod == $r.before.pod then "the agent runs in no new pod" else empty end),
    kept("task", "conversation"), resumed;
  def frozen_run:
    . as $r | [running, unseen] as $cannot | if $cannot != [] then $cannot[]
    elif $r.probe != null and $r.unready != null and $r.unready < $r.from - 10 then "UNKNOWN the container was not ready before the fault" else
      probed,
      (if $r.unready == null then "Kubernetes did not mark the container as not ready" else
        (if $r.unready > $r.from + 360 then "Kubernetes marked the container \($r.unready - $r.from) seconds after the fault, want at most 360" else empty end),
        (if $r.ending == null then "the daemon did not end the pod"
          elif $r.ending < $r.unready - 10 then "the daemon ended the pod \($r.unready - $r.ending) seconds before the mark"
          elif $r.ending > $r.unready + 30 then "the daemon ended the pod \($r.ending - $r.unready) seconds after the mark, want at most 30" else empty end) end),
      (if $r.both then "a new pod was there before the old one was gone" else empty end),
      (if $r.wrote != [] then "somebody wrote to the agent: \($r.wrote[0])" else empty end),
      (if $r.stays or $r.thawed != null then
        (if $r.early then "a new pod came while the old one stays" else empty end),
        (if others != [] then "somebody other than the controller was told: \(others[0])" else empty end),
        notice,
        (if controller == [] then empty
          elif $r.thawed == null then "UNKNOWN the fault did not end, so no new pod could come"
          elif $r.fresh == null then "no new pod came after the order of the controller"
          else $r | went_on end)
      else
        (if $r.told != [] then "somebody was told: \($r.told[0])" else empty end),
        ($r | went_on)
      end)
    end;
  def silent_run:
    . as $r | [running] as $cannot | if $cannot != [] then $cannot[]
    elif $r.replaced then "the pod was replaced" else
      [unseen,
        (if $r.silent == null and $r.notready == null then "UNKNOWN nobody read the node"
          elif ([$r.silent // 0, $r.notready // 0] | max) < 120
          then "UNKNOWN the node was silent for \($r.silent // 0) seconds and not ready for \($r.notready // 0), want at least 120" else empty end)] as $not_shown |
      [probed, ($r | kept("pod", "launch", "task", "conversation")),
        (if ($r.before.process // []) - ($r.after.process // []) == ($r.before.process // [])
          then "the process of the agent was \($r.before.process) and is \($r.after.process)" else empty end),
        (if $r.wrote != [] then "somebody wrote to the agent: \($r.wrote[0])" else empty end),
        (if $r.told != [] then "somebody was told: \($r.told[0])" else empty end),
        (if $r.call.cancelled != null then "the call of the agent was cancelled" else empty end)] as $wrong |
      if $wrong != [] then $wrong[] else $not_shown[] end
    end;
  def refused_run:
    . as $r | [unseen,
      (if $r.run == "create-refused" and $r.other then "UNKNOWN Kubernetes took a new pod" else empty end),
      (if $r.run == "old-pod-stays" and ($r.stays | not) then "UNKNOWN the old pod did not stay" else empty end)] as $cannot |
    if $r.both then "a new pod was there before the old one was gone"
    elif $cannot != [] then $cannot[]
    else ($r | notice), (if $r.wrote != [] then "somebody wrote to the agent: \($r.wrote[0])" else empty end)
    end;
  def wrong($run):
    .run = $run | [missing] as $missing | if $missing != [] then $missing[]
    elif $run | IN("sandbox", "sandbox-paused", "launcher-lock") then frozen_run
    elif $run | IN("silent-node", "silent-node-restart") then silent_run
    elif $run | IN("create-refused", "old-pod-stays") then refused_run
    else "UNKNOWN there is no run \($run)" end;'

judge_kind() { jq -r --arg run "$1" "$resumed$kind_judge"' wrong($run)' "$2"; }

self_test_kind() {
  jq -rn --arg runs "$kinds" "$resumed$kind_judge"'
    def told: "controller: The pod of X-1 failed 3 times in a row, so the daemon starts nothing of this issue any more, its architect included. Pod: legion/legion-x-1, UID O. Node: kind-worker. The last error: timed out after 10m0s";
    def good($run):
      {pod: "O", process: [7], launch: 1, task: "T", conversation: "C"} as $agent |
      {from: 1000, to: null, unseen: 7, issue: "X-1", name: "legion-x-1", node: "kind-worker", limit: 3, before: $agent,
        after: $agent, goes_on: true, prompts: [], wrote: [], told: [], messages: 4, probe: {period: 10, failures: 30},
        call: {name: "bash", began: 940, answered: null, cancelled: null}, unready: null, ending: null, both: false,
        replaced: false, died: null, stays: true, other: false, early: false, fresh: null, thawed: null, order: null,
        silent: null, notready: null} |
      if $run | IN("sandbox", "sandbox-paused", "launcher-lock") then
        . + {unready: 1305, ending: 1312, replaced: true, stays: false, other: true,
          died: "Gone: the launcher of pod legion-x-1 on node kind-worker did not answer, so the daemon ended the pod",
          prompts: ["A turn of yours was interrupted: no answer for\n- `: agent-restart-call; for"]} |
        .after += {pod: "N", process: [9], launch: 2}
      elif $run | IN("silent-node", "silent-node-restart") then . + {silent: 128, notready: 72, call: (.call + {answered: 1500})}
      elif $run == "create-refused" then . + {told: [told | sub("UID O. Node: kind-worker"; "UID none. Node: none")], stays: false}
      else . + {told: [told]} end;
    def stuck: . + {told: [told], thawed: 4000, order: 4010, fresh: 4020};
    def says($want; $run; change):
      [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] |
      says(""; .; .),
      says("UNKNOWN the agent before the fault"; .; .before.task = null),
      says("UNKNOWN the fault did not begin"; .; .from = null),
      says("UNKNOWN nobody looked at the pod for 61 seconds"; .; .unseen = 61),
      says("UNKNOWN nobody saw a message"; .; .messages = 0),
      says("somebody wrote to the agent: go on"; .; .wrote = ["go on"])),
    (("sandbox", "sandbox-paused", "launcher-lock") |
      says("the pod has no readiness probe"; .; .probe = null | .unready = null | .ending = null),
      says("did not mark the container"; .; .unready = null | .ending = null),
      says("361 seconds after the fault, want at most 360"; .; .unready = 1361 | .ending = 1362),
      says("the daemon did not end the pod"; .; .ending = null),
      says("31 seconds after the mark, want at most 30"; .; .ending = 1336),
      says("a new pod was there before"; .; .both = true),
      says("somebody was told: architect: look"; .; .told = ["architect: look"]),
      says("somebody was told: controller: "; .; .told = [told]),
      says("does not say that the launcher did not answer"; .; .died = "the pod was deleted"),
      says("the agent runs in no new pod"; .; .after.pod = null),
      says("the conversation of the agent was C and is D"; .; .after.conversation = "D"),
      says("does not say that a turn was interrupted"; .; .prompts = ["go on: agent-restart-call"]),
      says("UNKNOWN no call of the agent ran"; .; .call.began = null),
      says(""; .; stuck),
      says("the controller was not told"; .; stuck | .told = []),
      says("the controller was told 2 times"; .; stuck | .told = [told, told]),
      says("a new pod came while the old one stays"; .; stuck | .early = true),
      says("somebody other than the controller was told"; .; stuck | .told = [told, "architect: look"]),
      says("UNKNOWN the fault did not end"; .; .stays = true | .told = [told]),
      says("no new pod came after the order"; .; stuck | .fresh = null),
      says("the task of the agent was T and is U"; .; stuck | .after.task = "U"),
      says("the agent runs in no new pod"; .; stuck | .after.pod = "O"),
      says("no new turn of the agent began"; .; stuck | .prompts = [])),
    (("silent-node", "silent-node-restart") |
      says("the pod was replaced"; .; .replaced = true),
      says("the pod of the agent was O and is N"; .; .after.pod = "N"),
      says("the launch of the agent was 1 and is 2"; .; .after.launch = 2),
      says("the process of the agent was [7] and is [8]"; .; .after.process = [8]),
      says("somebody was told: controller: "; .; .told = [told]),
      says("the call of the agent was cancelled"; .; .call.cancelled = 1100),
      says("UNKNOWN the node was silent for 60 seconds and not ready for 20, want at least 120"; .; .silent = 60 | .notready = 20),
      says("UNKNOWN nobody read the node"; .; .silent = null | .notready = null),
      says(""; .; .silent = null | .notready = 120)),
    (("create-refused", "old-pod-stays") |
      says("the controller was not told"; .; .told = []),
      says("the controller was told 3 times"; .; .told = [told, told, told]),
      says("does not name the issue X-1"; .; .told[0] |= sub("X-1"; "X-2")),
      says("does not name the pod legion-x-1"; .; .told[0] |= sub("legion-x-1"; "legion-x-2")),
      says("failed 3 times in a row"; .; .told[0] |= sub("failed 3 times"; "failed 1 times")),
      says("has no last error"; .; .told[0] |= sub("error: .*"; "error: none")),
      says("a new pod was there before"; .; .both = true)),
    says("does not name the node kind-worker"; "old-pod-stays"; .told[0] |= sub("Node: kind-worker"; "Node: none")),
    says("names no node"; "create-refused"; .told[0] |= sub("Node: none"; "Node: ")),
    says("UNKNOWN Kubernetes took a new pod"; "create-refused"; .other = true),
    says("UNKNOWN the old pod did not stay"; "old-pod-stays"; .stays = false)' &&
    self_test_kind_reading
}

self_test_kind_reading() {
  local recorded said again early cut uncut
  recorded=$(mktemp -d)
  jq -nc '{pod: "O", process: [7], launch: 1, task: "T", conversation: "C"}' >"$recorded/before.json"
  jq -nc '{name: "legion-x-1", uid: "O", node: "kind-worker"}' >"$recorded/pod-before.json"
  printf '{"uid":"N"}' >"$recorded/pod.json"
  jq -nc '{attempts: [{id: "T", definition: {role: "implementer"}, launches: [1], report: null}]}' >"$recorded/work.json"
  jq -nc '[{role: "implementer", pids: [9], generation: 2, conversation: "C"}]' >"$recorded/agents.json"
  jq -nc '[{role: "implementer", died: "the launcher of pod legion-x-1 on node kind-worker did not answer"}]' >"$recorded/claims.json"
  jq -nc '[{at: 1001, to: "notifications.role.legion-x-x-1-implementer", status: 200, key: "a", text: "task", payload: {kind: "task-waiting"}}]' >"$recorded/published.json"
  jq -nc '{launch_failure_limit: 3}' >"$recorded/setting.json"
  jq -nc '[{at: 940, kind: "call", name: "bash", id: "1", text: ": agent-restart-call; for"}, {at: 1200, kind: "result", id: "1", text: "940"},
    {at: 1201, kind: "call", name: "bash", id: "2", text: ": agent-restart-call; for"},
    {at: 1205, kind: "message", text: "a message before the end of the pod"},
    {at: 1400, kind: "message", text: "A turn of yours was interrupted: agent-restart-call"}, {at: 1410, kind: "call", name: "bash", id: "3", text: "x"}]' \
    >"$recorded/conversation.json"
  {
    jq -nc '{at: 1005, pods: [{uid: "O", ready: true, probe: {period: 10, failures: 30}, unready: null, ending: null}]}'
    jq -nc '{at: 1310, pods: [{uid: "O", ready: false, probe: {period: 10, failures: 30}, unready: 1305, ending: 1312}]}'
    jq -nc '{at: 1350, pods: [{uid: "N", ready: true, probe: {period: 10, failures: 30}, unready: null, ending: null}]}'
  } >"$recorded/looks.jsonl"
  {
    jq -nc '{at: 1060, ready: "True", since: 500, renewed: 1055, kubelet: "T"}'
    jq -nc '{at: 1126, ready: "Unknown", since: 1090, renewed: 999, kubelet: "T"}'
  } >"$recorded/node.jsonl"
  said=$(down_at=1000 up_at='' order_at='' kind_reading launcher-lock "$recorded" X-1 |
    jq -c '[.goes_on, (.prompts | length), .unready, .ending, .stays, .gone, .other, .marked, .silent, .notready, .wrote, .told, .name, .before.pod, .after.pod]') ||
    said='the readings cannot be joined'
  again=$(down_at=1000 up_at='' thawed_at=1330 order_at=1340 kind_reading sandbox "$recorded" X-1 |
    jq -c '[.goes_on, (.prompts | length), .early, .fresh, .thawed, .order]') || again='the readings of a thaw cannot be joined'
  early=$(down_at=1000 up_at='' thawed_at=1330 order_at=1360 kind_reading sandbox "$recorded" X-1 | jq -c '[.early, .fresh]') ||
    early='the readings of an early pod cannot be joined'
  jq -c '.[4].text = "A turn of yours was interrupted: no answer" |
    . + [{at: 1312.3, kind: "result", id: "2", name: "bash", text: "[cancelled]\n1201"}] | sort_by(.at)' \
    "$recorded/conversation.json" >"$recorded/cut.json" && mv -- "$recorded/cut.json" "$recorded/conversation.json"
  cut=$(down_at=1000 up_at='' order_at='' kind_reading launcher-lock "$recorded" X-1 | jq -c "$resumed"'[.calls, [resumed]]') ||
    cut='the readings of a cut call cannot be joined'
  jq -c '(.[] | select(.kind == "result" and .id == "2") | .text) = "1201"' "$recorded/conversation.json" >"$recorded/cut.json" &&
    mv -- "$recorded/cut.json" "$recorded/conversation.json"
  uncut=$(down_at=1000 up_at='' order_at='' kind_reading launcher-lock "$recorded" X-1 | jq -c "$resumed"'[.calls, [resumed]]') ||
    uncut='the readings of an answered call cannot be joined'
  rm -rf "$recorded"
  [ "$said" = '[true,1,1305,1312,false,1350,true,1310,127,36,[],[],"legion-x-1","O","N"]' ] ||
    printf 'the reading of a run on a kind copy is %s\n' "$said"
  [ "$again $early" = '[true,1,false,1350,1330,1340] [true,null]' ] || printf 'the reading of a thaw is %s %s\n' "$again" "$early"
  [ "$cut" = '[[{"broken":true}],[]]' ] || printf 'the reading of a call cut by the end of the pod is %s\n' "$cut"
  [ "$uncut" = '[[{"broken":false}],["the first request to the model does not name the command that had no result"]]' ] ||
    printf 'the reading of a call answered before the end of the pod is %s\n' "$uncut"
}

kind_silence() {
  local end
  kind_faulty=yes
  kind_fault "$what" on 130 >"$dir/fault.json" || unknown "the kubelet was not stopped"
  end=$((SECONDS + 300))
  while [ "$SECONDS" -lt "$end" ]; do
    kind_fault node >>"$dir/node.jsonl" 2>>"$dir/node.err" || true
    watches 0 false || true
    sleep 3
  done
  kind_fault "$what" off >/dev/null 2>&1 || true
  watches 180 false || true
  take conversation published work agents pod claims
}

kind_freezes() {
  kind_faulty=yes
  kind_fault "$what" on "$(jq -r .name "$dir/pod-before.json")" >"$dir/fault.json" || unknown "the fault did not act"
  if watches 900 'last.pods | length > 0 and all(.uid != $before[0].pod)'; then
    talks 1200 'any(.[]; .at > $from + 360 and acts)' || true
    take conversation published work agents pod claims
  else
    kind_until_told
    [ -z "$held" ] || [ "$what" = launcher-lock ] || kind_thaws
    take work pod claims
    kind_lets_go
    take published
  fi
}

kind_thaws() {
  kind_fault "$what" off "$(jq -r .name "$dir/pod-before.json")" >/dev/null || unknown "the sandbox was not let go"
  kind_faulty='' thawed_at=$(date +%s)
  watches 600 'last.pods | all(.uid != $before[0].pod)' || true
  order_at=$(date +%s)
  staging "do" controller retry >"$dir/order.json" || unknown "the order of the controller was refused"
  if watches 900 'last.pods | any(.[]; .uid != $before[0].pod and .phase == "Running" and .ready and .ending == null)'; then
    talks 1200 'any(.[]; .at > '"$order_at"' and acts)' || true
    take conversation agents
  fi
}

kind_until_told() {
  local limit boot end after=''
  limit=$(jq '.launch_failure_limit // 3' "$dir/setting.json")
  boot=$(jq '.worker_boot_timeout_seconds // 120' "$dir/setting.json")
  end=$((SECONDS + limit * (boot + 600) + 600))
  while [ "$SECONDS" -lt "$end" ]; do
    watches 0 false || true
    if [ -z "$after" ] && controller_told; then
      held=yes
      staging "do" controller hold >/dev/null || unknown "the controller was not held"
      after=$((SECONDS + 2 * (boot + 120)))
    fi
    [ -z "$after" ] || [ "$SECONDS" -lt "$after" ] || return 0
    sleep 5
  done
}

# kind_lets_go: the daemon sends a notice only to an agent that answers, so a second notice waits while the controller is
# held.
kind_lets_go() {
  [ -n "$held" ] || return 0
  staging "do" controller go-on >/dev/null || unknown "the controller is still held"
  held=''
  sleep 180
}

kind_cannot_start() {
  kind_faulty=yes
  kind_fault "$what" on "$(jq -r .name "$dir/pod-before.json")" >"$dir/fault.json" || unknown "the fault did not act"
  kind_until_told
  take work pod claims
  kind_lets_go
  take published
}

kind_off() {
  [ -n "$kind_faulty" ] || return 0
  case $what in
    launcher-lock) return 0 ;;
    sandbox | sandbox-paused | microvm-sandbox)
      jq -es --slurpfile before "$dir/before.json" 'last.pods | any(.[]; .uid == $before[0].pod)' "$dir/looks.jsonl" >/dev/null 2>&1 ||
        return 0
      ;;
  esac
  kind_fault "$what" off "$(jq -r .name "$dir/pod-before.json")" >/dev/null ||
    printf 'the fault is still on for %s\n' "$issue" >&2
}

kind_run() {
  talks 1800 'place("paused") != null' || unknown "the agent did not begin its command"
  take_before
  cp "$dir/pod.json" "$dir/pod-before.json"
  KIND_CASE_NODE=$(jq -er .node "$dir/pod-before.json") || unknown "the pod has no node"
  export KIND_CASE_NODE
  : >"$dir/looks.jsonl"
  : >"$dir/node.jsonl"
  sleep 60
  watches 0 false || true
  down_at=$(date +%s)
  case $what in
    sandbox | sandbox-paused | launcher-lock | microvm-sandbox) kind_freezes ;;
    microvm-hypervisor) microvm_restarts ;;
    silent-node | silent-node-restart) kind_silence ;;
    create-refused | old-pod-stays) kind_cannot_start ;;
  esac
  kind_reading "$what" "$dir" "$issue" >"$dir/run.json" || unknown "the readings cannot be joined"
}
