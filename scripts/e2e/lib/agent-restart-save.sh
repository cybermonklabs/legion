# shellcheck shell=bash
saves='save-fails six-saves-fail'

second=''

both() {
  local status=0
  "$@" || status=$?
  # shellcheck disable=SC2030
  [ -z "$second" ] || (dir=$dir/second issue=$second && "$@") || status=$?
  return "$status"
}

reading() { cat -- "$dir/$1"; }

# shellcheck disable=SC2016
save_reading() {
  jq -n --arg issues "$issue $second" --argjson long "${down_at:-null}" --slurpfile samples <(both reading met.jsonl) \
    --slurpfile published <(both reading published.json) --slurpfile before <(both reading before.json) \
    --slurpfile after <(both reading claims.json) --slurpfile work <(both reading work.json) '
    ($issues | ascii_downcase | split(" ") - [""]) as $issues |
    def who: (.to | ascii_downcase) as $to | if $to | endswith("-controller") then "controller"
      elif any($issues[]; . as $one | $to | endswith("-\($one)-architect")) then "architect" else .to end;
    def text: .payload.reason? // .text;
    def agents: [add[] | select(.role == "implementer" and .pod != null) | {agent, pod, generation}] | sort_by(.agent);
    def refused($fault): [$issues[] as $one | [$samples[] | select(.fault == $fault and (.issue | ascii_downcase) == $one)] | sort_by(.at) as $at |
      [range(1; $at | length) | select($at[.].requests > $at[. - 1].requests) | $at[. - 1].at] | {first: first, last: last}];
    [[$published[][] | select((.payload.kind? // null) != "architect-escalation" and (text | test("outside (its pod|their pods)") and (test("conversation of the architect of ") | not))) |
        . + {who: who, text: text, took: (.status != null and .status >= 200 and .status < 300)}] |
      group_by([.to, (.key // "" | select(. != "")) // .at])[]] as $notices |
    {messages: ($published | add | length), long: $long, before: ($before | agents), after: ($after | agents),
      working: [$work[] | [.attempts[] | select(.definition.role == "implementer" and (.launches | length) > 0 and .report == null)] | length],
      brief: refused("brief"), refused: refused("long"),
      unanswered: ([$notices[] | select(any(.[]; .took) | not) | .[] | select(.status == null) | "\(.who): \(.text)"] | first),
      told: [$notices[] | select(any(.[]; .took)) | [.[] | select(.took or .status == null)] | first | {at, who, text}] | sort_by(.at)}'
}

# shellcheck disable=SC2016
at_work='[.[] | select(.kind == "result") | .id] as $ended | [commands[] | select((.at // 0) > $now - 60 and (.id | IN($ended[]) | not))] | length'

# shellcheck disable=SC2016
save_judge='
  def wrong($run):
    . as $r | {"save-fails": [1, "architect"], "six-saves-fail": [6, "controller"]}[$run] as [$agents, $owner] |
    [$r.told[] | select(.who == $owner)] as $right | [$r.told[] | select(.who != $owner)] as $others |
    [
      (if $r.messages == 0 then "UNKNOWN nobody saw a message about the issue" else empty end),
      (if $r.unanswered != null then "UNKNOWN a notice has no answer yet: \($r.unanswered)" else empty end),
      (if ($r.before | length) != $agents then "UNKNOWN \($r.before | length) agents ran, want \($agents)" else empty end),
      (if $r.before != $r.after then "UNKNOWN an agent ended or started again" else empty end),
      (if any($r.working[]; . != $agents / ($r.working | length)) then "UNKNOWN an agent ended its task while its saves failed" else empty end),
      (if $run == "save-fails" and any($r.brief[]; .first == null) then "UNKNOWN the store refused no save in the 30 seconds" else empty end),
      (if any($r.refused[]; .first == null) then "UNKNOWN the store refused no save in the 3 minutes" else empty end),
      (if any($r.refused[]; .first != null and .last - .first < 120) then "UNKNOWN the refusals lasted less than 2 minutes, so the agent did not work" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    [
      (if $run == "save-fails" then $r.told[] | select(.at < $r.long) | "the \(.who) was told of saves that failed for 30 seconds: \(.text)" else empty end),
      ($others[] | "the \(.who) was told: \(.text)"),
      (if $right == [] then "the \($owner) was not told" elif ($right | length) > 1 then "the \($owner) was told \($right | length) times" else empty end),
      ($right[] |
        (if $run == "save-fails" and .at > $r.refused[0].first + 120 then "the \($owner) was told \(.at - $r.refused[0].first | floor) seconds after the first refusal, want at most 120" else empty end),
        ([.text | scan("[A-Za-z0-9_-]+")] as $words | $r.before[].agent | select(. as $agent | $words | index($agent) == null) | "the notice does not name the agent \(.)"),
        (if .text | test("The error of the last save: \\S") then empty else "the notice does not give the error of the store" end))
    ] | unique[] end;'

judge_save() { jq -r --arg run "$1" "$save_judge"' wrong($run)' "$2"; }

self_test_save() {
  local second='' issue=X-1 down_at=1200 work
  # shellcheck disable=SC2016
  jq -rn "$save_judge"'
    def good($run): (if $run == "save-fails" then ["l-x-1-implementer"] else ["1", "2"] | map("l-x-\(.)-implementer" + ("", "-2", "-3")) end) as $agents |
      [$agents[] | {agent: ., pod: "P", generation: 1}] as $claims |
      {messages: 4, long: 1200, before: $claims, after: $claims, working: (if $run == "save-fails" then [1] else [3, 3] end), brief: [{first: 1000, last: 1025}], refused: [{first: 1205, last: 1375}],
        told: [{at: 1310, who: (if $run == "save-fails" then "architect" else "controller" end),
          text: "Not saved: \($agents | map("\(.)/2027") | join(", ")). The error of the last save: EOF"}]} |
      if $run == "save-fails" then . else .refused += .refused | .brief = [] end;
    def says($want; $run; change): [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    (("save-fails", "six-saves-fail") |
      says(""; .; .), says("UNKNOWN nobody saw a message"; .; .messages = 0), says("UNKNOWN a notice has no answer yet: architect: no"; .; .unanswered = "architect: no"),
      says("UNKNOWN an agent ended or started again"; .; .after[0].generation = 2),
      says("UNKNOWN an agent ended or started again"; .; .after[0].pod = "Q"), says("UNKNOWN an agent ended its task"; .; .working[-1] -= 1), says("agents ran, want"; .; .before |= .[1:]),
      says("UNKNOWN the store refused no save in the 3 minutes"; .; .refused[-1] = {first: null, last: null}),
      says("UNKNOWN the refusals lasted less than 2 minutes"; .; .refused[-1].last = 1324), says("was not told"; .; .told = []),
      says("was told 2 times"; .; .told += .told), says("the parent was told: no"; .; .told += [{at: 1310, who: "parent", text: "no"}]),
      says("does not name the agent l-x-1-implementer"; .; .told[0].text |= sub("l-x-1-implementer/"; "l-x-1-implementer-4/")),
      says("does not give the error"; .; .told[0].text |= sub("EOF"; ""))),
    says("UNKNOWN the store refused no save in the 30 seconds"; "save-fails"; .brief = [{first: null, last: null}]),
    says("told of saves that failed for 30 seconds"; "save-fails"; .told += [.told[0] | .at = 1120]),
    says("the controller was told"; "save-fails"; .told[0].who = "controller"), says("told 121 seconds after"; "save-fails"; .told[0].at = 1326),
    says("the architect was told"; "six-saves-fail"; .told += [.told[0] | .who = "architect"])'
  work=$(mktemp -d)
  mkdir "$work/second"
  local dir=$work
  second=X-2
  jq -cn '{issue: "X-1", fault: "long", at: (1200, 1205, 1210), requests: 2} | if .at == 1210 then .requests = 5 else . end' >"$work/met.jsonl"
  jq -cn '{issue: "X-2", fault: "long", at: (1201, 1206, 1211), requests: (.at // 0)}' >"$work/second/met.jsonl"
  echo '[{"agent":"l-x-1-implementer","role":"implementer","pod":"P","generation":1},{"agent":"l-x-1-architect","role":"architect","pod":"P","generation":1}]' |
    tee "$work/before.json" >"$work/claims.json"
  echo '[{"agent":"l-x-2-implementer","role":"implementer","pod":"Q","generation":1},{"agent":"l-x-2-tester","role":"tester","pod":"Q","generation":1},{"agent":"l-x-2-implementer-2","role":"implementer","pod":null,"generation":1}]' |
    tee "$work/second/before.json" >"$work/second/claims.json"
  jq -cn '{at: 1310, to: "notifications.role.legion-l-controller", key: "k", status: 200, text: "conversations-unsaved on X-1", payload: {kind: "conversations-unsaved", reason: "six outside their pods"}} |
    [(.status = null), (.at = 1311), (.key = "l" | .status = 503), (.key = "e" | .payload.kind = "architect-escalation"), (.key = "m" | .payload.reason = "The conversation of the architect of X-1 is not saved outside its pod"),
      (.key = "n" | .payload.reason = "another fault")]' >"$work/published.json"
  echo '{"attempts":[{"definition":{"role":"implementer"},"launches":[{}],"report":null},{"definition":{"role":"reviewer"},"launches":[{}],"report":null}]}' >"$work/work.json"
  echo '{"attempts":[{"definition":{"role":"implementer"},"launches":[{}],"report":{}},{"definition":{"role":"implementer"},"launches":[],"report":null}]}' >"$work/second/work.json"
  jq -c '. + [{at: (1312, 1313), to: "notifications.role.legion-l-x-2-architect", key: "", status: 200, text: "one outside its pod", payload: "a text"}]' \
    "$work/published.json" >"$work/second/published.json"
  save_reading >"$work/run.json"
  jq -e '.messages == 14 and .working == [1, 0] and .long == 1200 and .brief == [{first: null, last: null}, {first: null, last: null}] and
    .refused == [{first: 1205, last: 1205}, {first: null, last: null}] and [.before[].agent] == ["l-x-1-implementer", "l-x-2-implementer"] and
    .unanswered == null and .told == [{at: 1310, who: "controller", text: "six outside their pods"}, ({at: (1312, 1313), who: "architect", text: "one outside its pod"})]' "$work/run.json" >/dev/null || cat "$work/run.json"
  jq -c '. + [.[0] | (.key = "w" | .at = 1314), (.at = 1315) | .status = null]' "$work/published.json" >"$work/waits.json"
  mv "$work/waits.json" "$work/published.json"
  save_reading | jq -e '.unanswered == "controller: six outside their pods" and (.told | length) == 3' >/dev/null || echo "a notice without an answer is not seen"
  jq -cn '[{at: 900, id: "z"}, {at: 985, id: "a"}, {at: 992, id: "b"}, {at: 993, id: "c"}, {at: 994, id: "d", text: "another"} |
    {kind: "call", name: "bash", text: "agent-restart-call"} + .] + [{at: 991, id: "a", kind: "result"}]' |
    jq -e --argjson now 1000 "$talk $at_work == 2" >/dev/null || echo 'the number of agents at work is wrong'
  second=''
  both reading before.json >"$work/one.json" && cmp -s "$work/one.json" "$work/before.json" || echo 'a run with one issue reads another one too'
  rm -r "$work"
}

refuses() {
  local end
  both fault_on store refuse
  end=$((SECONDS + $1))
  while :; do
    both samples "$2" || unknown "nobody can read what the store refused"
    [ "$SECONDS" -lt "$end" ] || break
    sleep 5
  done
  both staging off || unknown "the fault did not end"
  faulty=''
}

samples() {
  staging met >"$dir/met.json" && jq -c --arg fault "$1" --arg issue "$issue" --argjson at "$(date +%s)" '{fault: $fault, issue: $issue, at: $at, requests: (map(.requests) | add // 0)}' \
    "$dir/met.json" >>"$dir/met.jsonl"
}

second_issue() {
  place=$dir/second
  runner create --case "agent-restart-$program-$what" --spec-file "$spec" "${planned[@]}" || unknown "the second issue was not made"
  second=$(jq -er .issue "$place/manifest.json") || unknown "the second issue was not made"
  place=''
}

saves_fail() {
  local end agents=1
  [ "$what" = save-fails ] || agents=3
  end=$((SECONDS + 1800))
  until both run_agents "$agents"; do
    [ "$SECONDS" -lt "$end" ] || unknown "not every agent works with $program"
    sleep 5
  done
  sleep 60
  # shellcheck disable=SC2016
  [ "$program" = codex ] || both talks 600 "$at_work >= $agents" || unknown "not every agent is at work, so nothing waits to be saved"
  both take claims
  both keep_before
  if [ "$what" = save-fails ]; then
    refuses 30 brief
    sleep 150
  fi
  down_at=$(date +%s)
  refuses 180 long
  both take work
  sleep 120
  both take claims published
  save_reading >"$dir/run.json" || unknown "the readings cannot be joined"
}

# shellcheck disable=SC2016
run_agents() {
  staging read agents >"$dir/agents.json" && jq -e --argjson want "$1" --arg program "$program" '[.[] | select(.role == "implementer")] |
    length == $want and all(.[]; if $program == "codex" then .program | IN("claude-code", "omp") | not else .program == $program end)' "$dir/agents.json" >/dev/null
}

keep_before() { cp -- "$dir/claims.json" "$dir/before.json"; }
