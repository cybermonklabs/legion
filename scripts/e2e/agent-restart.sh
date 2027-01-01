#!/usr/bin/env bash
# One case of "Legion notices that an agent is stuck" on staging, with a real agent.
#
#   agent-restart.sh --program NAME --case CASE --spec-file FILE --run-dir DIR
#   agent-restart.sh --self-test
#
# CASE is:
#   save-failure  the store that keeps the agent's conversation outside its pod refuses each write, first for
#                 30 seconds and then for 3 minutes, while the agent works. FILE asks for work of 15 minutes or more
#   frozen-pod    the pod of the issue stops answering, or only seems to. It has one run for each entry of RUNS below,
#                 each with an issue of its own in DIR/RUN. FILE asks for work of 45 minutes or more, and for one
#                 command of 10 minutes at its start. --run RUN does that run alone
#   hung-call     a call of an agent never ends, or only takes long. It has one run for each entry of CALLS below, each
#                 with an issue of its own in DIR/RUN. The deployment has tool_call_limit_seconds 120,
#                 model_call_limit_seconds 240 and wait_call_limit_seconds 480. FILE asks for work of 15 minutes or
#                 more. --run RUN does that run alone
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
# AGENT_RESTART_FAULT is an absolute executable of the staging environment. It is called as
#   FAULT on|off CASE ISSUE     starts or ends the fault: the store refuses each write of a conversation of ISSUE's
#                               agents, and every other request works
#   FAULT work CASE ISSUE       prints the answer of the staging Dispatch to GET /api/v2/issues/ISSUE/workflow
#   FAULT refused CASE ISSUE    prints {"agent": CLAIM, "error": TEXT, "at": [SECONDS...]}: the implementer's agent, and
#                               the store's word and the Unix time of each write that it refused since the last "on"
#   FAULT told CASE ISSUE       prints {"architect": [{"at": SECONDS, "text": TEXT}...], "others": [TEXT...]}: each
#                               notice about a conversation that is not saved, to the architect of ISSUE and to
#                               anybody else, the controller and people among them
# and in the case frozen-pod, where RUN takes the place of CASE, as
#   FAULT has RUN ISSUE         exit 0 where the project's pods can show RUN, exit 3 where they cannot: a sandbox to
#                               freeze, or a pod that the runtime suspends
#   FAULT on|off RUN ISSUE      starts or ends the fault of RUN (RUNS says what each is)
#   FAULT read RUN ISSUE        prints what the run needs, with each time in Unix seconds, or null for "never":
#     {"probe": {"period": SECONDS, "failures": COUNT}, "held": SECONDS for which the fault held,
#      "restarts": COUNT of the launcher's container, "node": NAME of the old pod's node,
#      "marked": when Kubernetes marked the launcher's container as not ready, "ended": when the daemon ended the
#      old pod because its launcher did not answer, "gone": when the old pod was gone, "started": when the first agent
#      started in a new pod,
#      "why": the daemon's word for the end of the agent, "before" and "after": {"task": ID, "conversation": ID} of the
#      agent, "wrote": [TEXT...] of each message to it, "architect" and "controller": [TEXT...] of each notice to them}
# and in the case hung-call, where RUN takes the place of CASE, as
#   FAULT has RUN ISSUE         exit 0 where the project can show RUN, exit 3 where it cannot
#   FAULT on|off RUN ISSUE      makes an agent of ISSUE begin the call of RUN (CALLS says what each is), or ends the call
#   FAULT read RUN ISSUE        prints what the run needs, with each time in Unix seconds, or null for "never":
#     {"limits": {"tool": SECONDS, "wait": SECONDS, "model": SECONDS} of the agent's start,
#      "call": {"name": NAME of the tool, or "model", "began": SECONDS, "answered": SECONDS or null,
#      "cancelled": SECONDS or null}, "prompts": [TEXT...] of each turn that began after the call,
#      "before" and "after": {"task": ID, "conversation": ID} of the agent, "architect" and "others": [TEXT...] of each
#      notice about the call to the architect of ISSUE and to anybody else}
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }

# judge DIR reads what the store refused and who was told: refused-short.json and told-short.json after the
# 30 seconds, refused.json and told.json after the 3 minutes. It prints one line for each observation that is
# missing, else one for each thing that is wrong.
judge() {
  jq -rn --slurpfile brief "$1/refused-short.json" --slurpfile early "$1/told-short.json" \
    --slurpfile refused "$1/refused.json" --slurpfile told "$1/told.json" '
    ($refused[0]) as $r | ($told[0]) as $t | ($early[0]) as $e |
    ($t.architect // [] | map(select(IN($e.architect[]?) | not))) as $late |
    def spans: (.at | type) == "array" and (.at | length) > 0;
    [
      (if ($brief[0] | spans | not) then "UNKNOWN the store refused no write in the 30 seconds" else empty end),
      (if ($r | spans | not) then "UNKNOWN the store refused no write in the 3 minutes" else empty end),
      (if ($r | spans) and ($r.at | max - min) < 120 then "UNKNOWN the refusals lasted less than 2 minutes, so the agent did not work" else empty end),
      (if any($r.agent, $r.error; (. // "") == "") then "UNKNOWN the agent or the word of the store is missing" else empty end),
      (if [$e.architect, $e.others, $t.architect, $t.others | type] != ["array", "array", "array", "array"]
        then "UNKNOWN who was told is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (if $e.architect != [] then "the architect was told of refusals that lasted 30 seconds" else empty end),
    (if $e.others + $t.others != [] then "somebody other than the architect was told: \($e.others + $t.others | first)" else empty end),
    (if ($late | length) != 1 then "the architect was told \($late | length) times of the refusals of 3 minutes, want once" else empty end),
    ($late[] |
      (if .at < ($r.at | min) + 60 then "the architect was told \(.at - ($r.at | min)) seconds after the first refusal, want at least 60" else empty end),
      (if .at > ($r.at | min) + 120 then "the architect was told \(.at - ($r.at | min)) seconds after the first refusal, want at most 120" else empty end),
      (if .text | contains($r.agent) | not then "the notice does not name the agent \($r.agent)" else empty end),
      (if .text | contains($r.error) | not then "the notice does not give the word of the store, \($r.error)" else empty end))
    end'
}

# RUNS: what each run does.
#   paused       each process of the pod is paused in a turn, and the runtime can still end the pod
#   sandbox      the sandbox of the pod is frozen, so that the runtime cannot end the pod while the fault is on
#   tool-call    the agent runs one command of 10 minutes
#   slow-start   the container of the launcher starts slowly, and answers before worker_boot_timeout_seconds
#   restarted    Kubernetes starts the container of the launcher again in the same pod
#   cut-network  the daemon reaches no launcher
#   silent-node  the node of the pod does not report to Kubernetes for two minutes
#   suspended    the runtime suspends the pod while its agents wait
runs='paused sandbox tool-call slow-start restarted cut-network silent-node suspended'

# shellcheck disable=SC2016
frozen_judge='
  def wrong($run):
    ([.probe.period, .probe.failures | numbers | select(. > 0)]) as $settings |
    (if $settings | length == 2 then $settings[0] * $settings[1] else 0 end) as $probe |
    ({"tool-call": ([$probe, 600] | max), "cut-network": $probe, "suspended": $probe, "silent-node": 120}[$run] // 1) as $least |
    [
      (if $probe == 0 then "UNKNOWN the settings of the probe are missing" else empty end),
      (if [.architect, .controller, .wrote | type] != ["array", "array", "array"] then "UNKNOWN who was told is missing" else empty end),
      (if any(.before.task, .before.conversation; (. // "") == "") then "UNKNOWN the work of the agent before the fault is missing" else empty end),
      (if (.held // 0) < $least then "UNKNOWN the fault held \(.held // 0) seconds, want at least \($least)" else empty end),
      (if $run == "restarted" and (.restarts // 0) < 1 then "UNKNOWN the container was not started again" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (if $settings != [10, 30] then "the probe asks every \($settings[0]) seconds and gives up after \($settings[1]) failures, want 10 and 30" else empty end),
    (if .wrote != [] then "somebody wrote to the agent: \(.wrote[0])" else empty end),
    (if $run != "sandbox" and .after != .before then "the agent did not go on with the same task in the same conversation" else empty end),
    (if $run != "sandbox" and .architect + .controller != [] then "somebody was told: \(.architect + .controller | first)" else empty end),
    if $run | IN("paused", "sandbox") then
      (if .marked == null then "Kubernetes did not mark the pod"
        elif .ended == null then "the daemon did not end the pod"
        elif .ended < .marked then "the daemon ended the pod \(.marked - .ended) seconds before the mark"
        elif .ended > .marked + 30 then "the daemon ended the pod \(.ended - .marked) seconds after the mark, want at most 30" else empty end),
      (if .started != null and (.gone == null or .started < .gone) then "an agent started in a new pod before the old one was gone" else empty end),
      if $run == "paused" then
        (if (.why // "") == "" then "the daemon does not say why the agent ended" else empty end),
        (if .started == null then "no agent started in a new pod" else empty end)
      else
        (if .controller | length != 1 then "the controller was told \(.controller | length) times, want once" else empty end),
        (.node as $node | .controller[0] // empty |
          (if contains($node) | not then "the notice does not name the node \($node)" else empty end),
          (if contains("starts nothing of this issue") | not then "the notice does not say that the daemon starts nothing of the issue" else empty end))
      end
    elif .ended != null or .started != null then "the pod was replaced" else empty end
    end;'

judge_frozen() { jq -r --arg run "$1" "$frozen_judge"' wrong($run)' "$2"; }

# It prints one line for each run that the judge does not judge as it must.
self_test_frozen() {
  jq -rn --arg runs "$runs" "$frozen_judge"'
    def good($run):
      {probe: {period: 10, failures: 30}, held: 700, restarts: 1, node: "n1", marked: null, ended: null, gone: null, started: null, why: null,
        before: {task: "T", conversation: "C"}, after: {task: "T", conversation: "C"}, wrote: [], architect: [], controller: []} |
      if $run == "paused" then . + {marked: 1000, ended: 1010, gone: 1040, started: 1060, why: "its launcher did not answer"}
      elif $run == "sandbox" then . + {marked: 1000, ended: 1010, after: null, controller: ["the pod p1 on node n1 failed, so the daemon starts nothing of this issue any more"]} else . end;
    def says($want; $run; change):
      [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] | says(""; .; .)),
    ($runs / " " | .[2:][] | says("the pod was replaced"; .; .ended = 1010)),
    says("Kubernetes did not mark the pod"; "sandbox"; .marked = null | .ended = null),
    says("the daemon did not end the pod"; "paused"; .ended = null),
    says("31 seconds after the mark"; "paused"; .ended = 1031),
    says("1 seconds before the mark"; "paused"; .ended = 999),
    says("gives up after 1 failures"; "paused"; .probe.failures = 1),
    says("does not say that the daemon starts nothing"; "sandbox"; .controller = ["3 pods stopped answering within a day, the last on node n1"]),
    says("asks every 1 seconds"; "sandbox"; .probe.period = 1),
    says("before the old one was gone"; "paused"; .started = 1039),
    says("before the old one was gone"; "sandbox"; .started = 1060),
    says("does not say why"; "paused"; .why = null),
    says("no agent started in a new pod"; "paused"; .started = null),
    says("did not go on with the same task"; "paused"; .after.conversation = "D"),
    says("somebody wrote to the agent: go on"; "paused"; .wrote = ["go on"]),
    says("somebody was told: look"; "paused"; .architect = ["look"]),
    says("somebody was told: look"; "tool-call"; .controller = ["look"]),
    says("the controller was told 0 times"; "sandbox"; .controller = []),
    says("the controller was told 2 times"; "sandbox"; .controller += .controller),
    says("does not name the node n1"; "sandbox"; .controller = ["the pod p1"]),
    says("UNKNOWN the settings of the probe"; "paused"; .probe.failures = null),
    says("UNKNOWN who was told"; "sandbox"; .controller = null),
    says("UNKNOWN the work of the agent"; "paused"; .before.task = null),
    says("UNKNOWN the fault held 0 seconds"; "paused"; .held = null),
    says("UNKNOWN the fault held 599 seconds"; "tool-call"; .held = 599),
    says("UNKNOWN the fault held 119 seconds"; "silent-node"; .held = 119),
    says("UNKNOWN the fault held 299 seconds"; "cut-network"; .held = 299),
    says("UNKNOWN the container was not started again"; "restarted"; .restarts = 0)'
}

# CALLS: what each run does.
#   tool-call-hangs   a tool call of a worker never returns
#   model-call-hangs  a call of the model of a worker never returns
#   architect-hangs   a tool call of the architect never returns
#   subagent-hangs    a worker waits for a subagent that never ends
#   slow-model        a call of the model answers after 3 minutes
#   own-deadline      a tool call with a time limit of its own of 6 minutes answers after 5 minutes
#   slow-subagent     a worker waits 5 minutes for a subagent
calls='tool-call-hangs model-call-hangs architect-hangs subagent-hangs slow-model own-deadline slow-subagent'

# shellcheck disable=SC2016
hung_judge='
  def wrong($run):
    ({"tool-call-hangs": .limits.tool, "architect-hangs": .limits.tool, "model-call-hangs": .limits.model, "subagent-hangs": .limits.wait}[$run]) as $limit |
    ({"slow-model": 180, "own-deadline": 300, "slow-subagent": 300}[$run]) as $long |
    (if .call.name == "model" then "a call of the model" else .call.name end) as $name |
    (if .call.name == "model" then "a call of its model" else .call.name end) as $told |
    [
      (if [.limits.tool, .limits.model, .limits.wait] != [120, 240, 480] then "UNKNOWN the limits of the deployment are \(.limits), want 120, 240 and 480 seconds" else empty end),
      (if (.call.began | type) != "number" or ($name // "") == "" then "UNKNOWN the agent did not begin the call" else empty end),
      (if $long != null and .call.answered != null and .call.answered < .call.began + $long then "UNKNOWN the call took \(.call.answered - .call.began) seconds, want at least \($long)" else empty end),
      (if [.prompts, .architect, .others | type] != ["array", "array", "array"] then "UNKNOWN the later turns or who was told is missing" else empty end),
      (if any(.before.task, .before.conversation; (. // "") == "") then "UNKNOWN the work of the agent before the call is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (if .others != [] then "somebody other than the architect was told: \(.others[0])" else empty end),
    (if .after != .before then "the agent did not go on with the same task in the same conversation" else empty end),
    if $limit != null then
      (if .call.answered != null and .call.answered <= (.call.cancelled // .call.answered)
        then "the call was answered after \(.call.answered - .call.began) seconds, so it did not hang" else empty end),
      (if .call.cancelled == null then "the call was not cancelled"
        elif .call.cancelled < .call.began + $limit or .call.cancelled > .call.began + $limit + 60
        then "the call was cancelled after \(.call.cancelled - .call.began) seconds, want \($limit) to \($limit + 60)" else empty end),
      (if .prompts | length != 1 then "\(.prompts | length) new turns began after the call, want one: \(.prompts)" else empty end),
      (.prompts[0] // empty | if contains("was cancelled") | not then "the new turn does not say that a turn was cancelled"
        elif contains($name) | not then "the new turn does not name the call \($name)" else empty end),
      (if $run == "architect-hangs" then
        (if .architect != [] then "the architect was told of its own call: \(.architect[0])" else empty end)
      elif .architect | length != 1 then "the architect was told \(.architect | length) times, want once"
      elif .architect[0] | contains($told) | not then "the notice to the architect does not name \($told)" else empty end)
    else
      (if any(.prompts[]; contains("was cancelled")) then "a new turn says that a turn was cancelled" else empty end),
      (if .call.cancelled != null then "a call that only took long was cancelled"
        elif .call.answered == null then "the call was not answered" else empty end),
      (if .architect != [] then "the architect was told: \(.architect[0])" else empty end)
    end end;'

judge_hung() { jq -r --arg run "$1" "$hung_judge"' wrong($run)' "$2"; }

self_test_hung() {
  jq -rn --arg runs "$calls" "$hung_judge"'
    def good($run):
      {limits: {tool: 120, wait: 480, model: 240}, call: {name: "Bash", began: 1000, answered: null, cancelled: null}, prompts: [],
        before: {task: "T", conversation: "C"}, after: {task: "T", conversation: "C"}, architect: [], others: []} |
      if $run | endswith("-hangs") then
        (if $run == "model-call-hangs" then .call.name = "model" else . end) |
        .call.cancelled = 1005 + (if $run == "model-call-hangs" then .limits.model elif $run == "subagent-hangs" then .limits.wait else .limits.tool end) |
        .prompts = ["A turn of yours was cancelled: \(if .call.name == "model" then "a call of the model" else .call.name end)"] |
        if $run == "architect-hangs" then . else .architect = ["cancelled, because \(if .call.name == "model" then "a call of its model" else "a call of its tool " + .call.name end)"] end
      else .call.answered = 1301 end;
    def says($want; $run; change):
      [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] | says(""; .; .)),
    ($runs / " " | .[:4][] | says("the call was not cancelled"; .; .call.cancelled = null)),
    ($runs / " " | .[4:][] | says("a call that only took long was cancelled"; .; .call.cancelled = 1125)),
    ($runs / " " | .[:4][] | says("the call was answered after 1 seconds, so it did not hang"; .; .call.answered = 1001)),
    says("the call was answered after 1 seconds, so it did not hang"; "tool-call-hangs"; .call |= (.answered = 1001 | .cancelled = null)),
    says(""; "tool-call-hangs"; .call.answered = .call.cancelled + 1),
    says("after 119 seconds"; "tool-call-hangs"; .call.cancelled = 1119),
    says("after 181 seconds"; "tool-call-hangs"; .call.cancelled = 1181),
    says("after 125 seconds"; "subagent-hangs"; .call.cancelled = 1125),
    says("0 new turns"; "tool-call-hangs"; .prompts = []),
    says("2 new turns"; "tool-call-hangs"; .prompts += .prompts),
    says("does not name the call Bash"; "tool-call-hangs"; .prompts = ["A turn of yours was cancelled"]),
    says("2 new turns"; "tool-call-hangs"; .prompts += ["Continue the task again."]),
    says("2 new turns"; "tool-call-hangs"; .prompts |= ["Continue the task again."] + .),
    says("does not say that a turn was cancelled"; "tool-call-hangs"; .prompts = ["A turn of yours was interrupted: Bash"]),
    says("does not name Bash"; "tool-call-hangs"; .architect = ["cancelled"]),
    says("does not name a call of its model"; "model-call-hangs"; .architect = ["cancelled"]),
    says("a new turn says that a turn was cancelled"; "slow-model"; .prompts = ["A turn of yours was cancelled"]),
    says("told 0 times"; "tool-call-hangs"; .architect = []),
    says("told 2 times"; "subagent-hangs"; .architect += .architect),
    says("told of its own call"; "architect-hangs"; .architect = ["cancelled"]),
    says("somebody other than the architect was told: look"; "tool-call-hangs"; .others = ["look"]),
    says("did not go on with the same task"; "model-call-hangs"; .after.task = null),
    says("the call was not answered"; "slow-model"; .call.answered = null),
    says("the architect was told: look"; "slow-model"; .architect = ["look"]),
    says("UNKNOWN the limits of the deployment"; "tool-call-hangs"; .limits.tool = 3600),
    says("UNKNOWN the agent did not begin the call"; "tool-call-hangs"; .call.began = null),
    says("UNKNOWN the call took 299 seconds"; "own-deadline"; .call.answered = 1299),
    says("UNKNOWN the later turns"; "tool-call-hangs"; .prompts = null),
    says("UNKNOWN the work of the agent"; "tool-call-hangs"; .before.task = null)'
}

self_test() {
  local faults=0
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  local text='the agent legion-x-1-implementer is not saved: read-only store'
  good() {
    printf '{"agent":"legion-x-1-implementer","error":"read-only store","at":[100,128]}' >"$work/refused-short.json"
    printf '{"agent":"legion-x-1-implementer","error":"read-only store","at":[1000,1090,1178]}' >"$work/refused.json"
    printf '{"architect":[],"others":[]}' >"$work/told-short.json"
    printf '{"architect":[{"at":1065,"text":"%s"}],"others":[]}' "$text" >"$work/told.json"
  }
  # expect WANTED-WORDS [FILE CONTENT]...: the judge says the words, or nothing where they are empty.
  expect() {
    local said want=$1
    good
    shift
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/$1"
      shift 2
    done
    said=$(judge "$work")
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test, want "%s", got "%s"\n' "$want" "$said" >&2
      faults=1
    fi
  }
  expect ""
  expect "told 0 times" told.json '{"architect":[],"others":[]}'
  expect "told 2 times" told.json '{"architect":[{"at":1065,"text":"'"$text"'"},{"at":1067,"text":"'"$text"'"}],"others":[]}'
  expect "that lasted 30 seconds" told-short.json '{"architect":[{"at":101,"text":"'"$text"'"}],"others":[]}'
  expect "told 0 times" told-short.json '{"architect":[{"at":101,"text":"x"}],"others":[]}' told.json '{"architect":[{"at":101,"text":"x"}],"others":[]}'
  expect "somebody other than the architect was told: six agents" told.json '{"architect":[{"at":1065,"text":"'"$text"'"}],"others":["six agents"]}'
  expect "121 seconds after the first refusal" told.json '{"architect":[{"at":1121,"text":"'"$text"'"}],"others":[]}'
  expect "" told.json '{"architect":[{"at":1120,"text":"'"$text"'"}],"others":[]}'
  expect "31 seconds after the first refusal, want at least 60" told.json '{"architect":[{"at":1031,"text":"'"$text"'"}],"others":[]}'
  expect "" told.json '{"architect":[{"at":1060,"text":"'"$text"'"}],"others":[]}'
  expect "does not name the agent" told.json '{"architect":[{"at":1065,"text":"read-only store"}],"others":[]}'
  expect "does not give the word of the store" told.json '{"architect":[{"at":1065,"text":"legion-x-1-implementer"}],"others":[]}'
  expect "UNKNOWN the store refused no write in the 30 seconds" refused-short.json '{"agent":"a","error":"e","at":[]}'
  expect "UNKNOWN the store refused no write in the 3 minutes" refused.json '{"agent":"a","error":"e","at":[]}'
  expect "UNKNOWN the refusals lasted less" refused.json '{"agent":"a","error":"e","at":[1000,1040]}'
  expect "UNKNOWN the agent or the word" refused.json '{"agent":"a","at":[1000,1178]}'
  expect "UNKNOWN who was told" told.json '{"architect":[]}'
  expect "UNKNOWN who was told" told-short.json null
  local frozen
  frozen=$(self_test_frozen) || frozen='the judge of frozen-pod does not run'
  if [ -n "$frozen" ]; then
    printf 'FAIL self-test of frozen-pod: %s\n' "$frozen" >&2
    faults=1
  fi
  local hung
  hung=$(self_test_hung) || hung='the judge of hung-call does not run'
  if [ -n "$hung" ]; then
    printf 'FAIL self-test of hung-call: %s\n' "$hung" >&2
    faults=1
  fi
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir='' only=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    --run) only=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
case $case in save-failure) each='' ;; frozen-pod) each=$runs ;; hung-call) each=$calls ;; *) unknown "case '$case'" ;; esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ -x "${AGENT_RESTART_FAULT:-}" ] || unknown "AGENT_RESTART_FAULT names no executable"

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

if [ -n "$each" ] && [ -z "$only" ]; then
  status=0
  for run in $each; do
    said=0
    env "$AGENT_RESTART_FAULT" has "$run" - || said=$?
    if [ "$said" = 3 ]; then
      printf 'skipped %s %s: the project cannot show it\n' "$program" "$run"
      continue
    fi
    [ "$said" = 0 ] || unknown "nobody can say whether the project can show $run"
    said=0
    "$0" --program "$program" --case "$case" --run "$run" --spec-file "$spec" --run-dir "$dir/$run" || said=$?
    if [ "$said" = 1 ] || { [ "$said" != 0 ] && [ "$status" = 0 ]; }; then status=$said; fi
  done
  exit "$status"
fi
what=$case
if [ -n "$each" ]; then
  what=$only
  [[ " $each " == *" $only "* ]] || unknown "run '$only'"
fi

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
fault() { env "$AGENT_RESTART_FAULT" "$1" "$what" "$issue"; }
works() { fault work >"$dir/workflow.json" && jq -e 'any(.attempts[]; .definition.role == "implementer" and (.launches | length) > 0 and .report == null)' "$dir/workflow.json" >/dev/null; }

# refuses SECONDS SUFFIX: the store refuses writes for so long, and two minutes later nobody can still be told of it.
refuses() {
  faulty=yes
  fault on || unknown "the fault did not start"
  sleep "$1"
  fault refused >"$dir/refused$2.json" || unknown "nobody can read what the store refused"
  fault off || unknown "the fault did not end"
  faulty=''
  works || unknown "the implementer ended its work during the fault"
  sleep 120
  fault told >"$dir/told$2.json" || unknown "nobody can read who was told"
}

# waits SECONDS JQ: reads the run into run.json until JQ holds. It ends quietly after SECONDS, and the judge says what is missing.
waits() {
  local end=$((SECONDS + $1))
  while :; do
    fault read >"$dir/run.json" || unknown "nobody can read the run"
    if jq -e "$2" "$dir/run.json" >/dev/null || [ "$SECONDS" -ge "$end" ]; then return; fi
    sleep 10
  done
}

# frozen does the run of $what. The controller hears after three failures of the pod in a row, and nothing of the issue
# starts after that, so no second notice may come.
frozen() {
  faulty=yes
  fault on || unknown "the fault did not start"
  case $what in
    paused) waits 1200 '.started != null' ;;
    sandbox)
      waits 3600 '.controller != []'
      sleep 1800
      fault read >"$dir/run.json" || unknown "nobody can read the run"
      ;;
    silent-node) sleep 130 ;;
    slow-start | restarted) sleep 300 ;;
    *) sleep 660 ;;
  esac
  fault off || unknown "the fault did not end"
  faulty=''
  [ "$what" != sandbox ] || return 0
  sleep 120
  fault read >"$dir/run.json" || unknown "nobody can read the run"
}

# hung does the run of $what. The longest limit is 8 minutes, and each call that only takes long answers within 6.
hung() {
  faulty=yes
  fault on || unknown "the agent did not begin the call"
  waits 720 '.call.cancelled != null or .call.answered != null'
  sleep 180
  fault read >"$dir/run.json" || unknown "nobody can read the run"
  fault off || unknown "the call did not end"
  faulty=''
}

[ ! -e "$dir" ] || unknown "$dir is there already"
issue='' faulty=''
finish() {
  local status=$?
  trap '' INT TERM HUP
  if [ -n "$faulty" ] && ! fault off; then printf 'the fault is still on for %s\n' "$issue" >&2; fi
  if [ -e "$dir/manifest.json" ]; then
    runner capture --label end >/dev/null || true
    runner cleanup --abort || printf 'cleanup of the issue in %s failed\n' "$dir/manifest.json" >&2
  fi
  exit "$status"
}
trap finish EXIT

runner create --case "agent-restart-$program-$what" --spec-file "$spec" || unknown "the issue was not made"
issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
runner start || unknown "the issue was not started"
end=$((SECONDS + 3600))
until works; do
  [ "$SECONDS" -lt "$end" ] || unknown "no implementer started"
  sleep 5
done
if [ "$case" = frozen-pod ]; then
  frozen
  wrong=$(judge_frozen "$what" "$dir/run.json") || unknown "the observations cannot be read"
elif [ "$case" = hung-call ]; then
  hung
  wrong=$(judge_hung "$what" "$dir/run.json") || unknown "the observations cannot be read"
else
  refuses 30 -short
  refuses 180 ''
  wrong=$(judge "$dir") || unknown "the observations cannot be read"
fi
case $wrong in
  '') printf 'ok %s %s\n' "$program" "$what" ;;
  UNKNOWN*) unknown "$program $what: ${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL %s %s\n%s\n' "$program" "$what" "$wrong" >&2
    exit 1
    ;;
esac
