#!/usr/bin/env bash
# One case of "a report arrives once" on staging, with a real agent.
#
#   agent-report.sh --program claude-code --case CASE --spec-file FILE --run-dir DIR
#   agent-report.sh --self-test
#
# The name after --program must be the program that the implementer runs: only the conversations of Claude Code can
# be read. CASE is through or other, the two controls, or lost-answer, killed, refused or replaced; the guide
# scripts/e2e/docs/agent-report.md says what each does. AGENT_REPORT_HOLD is the seconds of the fault.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }

# The implementer's work as Dispatch records it: attempts, launches and the receipt of each, with its launch.
work_of() {
  jq '[.attempts[] | select(.definition.role == "implementer")
    | {id, launches: (.launches | length), receipt: (.report.id // null), from: (.report.launch // null), status: (.report.status // null),
      facts: (.report | if . then [.summary, .body, .commit, .pull_request.number] | map(. // "") else null end)}]' "$1"
}

matched_in() {
  jq --arg rules "$1" '[.[:($rules / " " | length)], ($rules / " ")] | transpose
    | map({(.[1]): (if .[1] == "report" then .[0].same else .[0].requests end)}) | add'
}
program_in() {
  jq -r --arg agents "$1" '[.[] | select(.agent | IN($agents / " " | .[])) | .program]
    | if index("claude-code") then "claude-code" else unique | join(", ") end'
}
got_task() {
  jq -e '[.[] | select(.kind == "call" and (.text | fromjson | .command? // "" | tostring | test("\\bdispatch (task start|start-task)\\b"))) | .id] as $starts
    | any(.[]; .kind == "result" and (.id | IN($starts[])) and (.text | test("(^|\n)dispatch (task start|start-task): ") | not))' >/dev/null
}
told_in() {
  jq '{worker: [.[] | select((.kind == "message" and (.text | test("A report that you saved was refused[.] The answer has the status [0-9]+: ")))
    or (.kind == "result" and (.text | test("dispatch report: refused [(][0-9]+[)]: ")))) | .text]}'
}
held_in() {
  jq --arg pod "$1" '[.[] | select((.msg | tostring | contains("the pod of this update round is held")) and .pod == $pod)] | last
    | if . then {pod: $pod, reason: "reportOwed: \((.reportOwed // []) | if . == [] then "nobody" else map(tojson) | join(",") end)"} else null end'
}

judge() {
  local file files=()
  for file in before during after later disk-before disk-during disk-after disk-end seen matched held told; do
    files+=(--slurpfile "${file//-/_}" "$2/$file.json")
  done
  jq -rn --arg case "$1" "${files[@]}" '
    def which: {key, attempt, launch};
    def id: type == "string" and . != "";
    # The plan has one task for the implementer, so each further attempt is an agent that started again.
    def more: map(.id) != ($before[0] | map(.id));
    def reason:
      if type == "object" and (.code | id) and (.error | id) then [.code, .error] else null end;
    def told_reason:
      [split("\n")[]
        | select(startswith("dispatch report: refused ") or startswith("A report that you saved was refused."))
        | (capture("^(?:dispatch report: refused [(][45][0-9]{2}[)]|A report that you saved was refused[.] The answer has the status [45][0-9]{2}): (?<body>.*)$")
        | .body) // null] |
      if length == 1 then try (.[0] | fromjson | reason) catch null else null end;
    ($during[0]) as $d | ($after[0]) as $a | ($later[0]) as $l | ($told[0]) as $t |
    ($disk_before[0]) as $old | ($disk_during[0]) as $disk | ($disk_after[0]) as $answered | ($disk_end[0]) as $end |
    ($old.pod) as $pod |
    def unmet: ($matched[0] | type) != "object" or $matched[0] == {} or any($matched[0][]; . < 1);
    if $case | IN("through", "other") then
      ([$l[] | select(.receipt != null)] | length) as $receipts |
      if unmet then "UNKNOWN the fault met no request of the issue"
      elif $receipts != 1 then "Dispatch has \($receipts) reports, want one"
      elif ($l | more) or any($l[]; .launches != 1 or (.receipt != null and (.status | IN("accepted", "applied") | not)))
        then "a report did not count, or an agent started again" else empty end
    else
    ($case == "lost-answer") as $counted |
    [($d + $a + $l)[] | select(.receipt != null)] as $observed |
    [$old.reports[]? | select(.answer == null and (.key // "") != "" and (.attempt | IN($d[].id)))] as $waits |
    ([$waits[] | select(IN($disk.reports[]?))] | first) as $saved |
    ([$seen[0][]?] | unique) as $history |
    [$history[] | select(.answer != null) | . + {said: (.answer | fromjson? // {})}] as $answers |
    [$answers[] | select(.said.code? != null)] as $refusals |
    ([$refusals[] | select(which == ($saved | which)) | .said] | first) as $reason |
    any($waits[] | which; IN($disk.reports[]? | which)) as $kept |
    [
      if ($pod | id) and ($disk.pod | id) and $waits != [] and ($counted or all($d[]; .receipt == null)) then
        (if $case == "replaced" and $disk.pod != $pod and ($kept | not)
          then "the pod was replaced while its report had no answer" else empty end),
        (if ($disk.pod == $pod or ($case == "replaced" and ($kept | not)))
            and (($d | more) or any($d[]; . as $w | any($waits[]; .attempt == $w.id and .launch < $w.launches)))
          then "an agent started again while its report had no answer" else empty end)
      else empty end
    ] as $early |
    [
      (if [$pod, $disk.pod, $answered.pod] | all(id) | not then "UNKNOWN the ID of the pod is missing" else empty end),
      (if unmet then "UNKNOWN the fault met no request of the issue" else empty end),
      (if any($d[]; .id == $saved.attempt and .launches == $saved.launch) | not
        then "UNKNOWN the saved report of the first launch is missing" else empty end),
      (if $disk.pod != $pod then "UNKNOWN the pod changed during the fault" else empty end),
      (if ($counted | not) and any($d[]; .receipt != null) then "UNKNOWN the fault did not keep the report from Dispatch"
      elif $counted and all($d[]; .receipt == null) then "UNKNOWN Dispatch did not take the report during the fault" else empty end),
      (if any($observed[]; .status == null or .from == null)
        then "UNKNOWN the status or the launch of a receipt is missing" else empty end),
      (if any($observed[]; (.id | id | not) or (.receipt | id | not))
        then "UNKNOWN the attempt or receipt ID is missing" else empty end),
      (if any(($saved, $observed[], $answers[]); (.facts | type) != "array" or .facts == [])
        then "UNKNOWN the facts of a saved report or receipt are missing" else empty end),
      (if $case == "killed" and $disk.agent != false then "UNKNOWN the agent program did not end during the fault" else empty end),
      (if $case == "replaced" then
        (if $held[0].pod != $pod
            or ($held[0].reason // "" | test("^reportOwed: .*\"implementer ") | not)
          then "UNKNOWN no replacement of the pod was due and held for its report" else empty end),
        (if $answered.pod != $pod then "UNKNOWN which came first, the answer to the report or the new pod" else empty end),
        (if ($end.pod | id | not) or ($end.reports | type) != "array"
          then "UNKNOWN the pod after the answer, or its list of reports, is missing" else empty end)
      else empty end),
      (if $case == "refused" and ($reason == null or any($refusals[]; (.said | reason) == null)) then "UNKNOWN nobody saw why Dispatch refused the report" else empty end),
      (if $case == "refused" and ($t.worker | type) != "array" then "UNKNOWN what the worker was told is missing" else empty end)
    ] as $missing |
    if $early != [] then $early[]
    elif any($history | group_by(.key)[]; (map({attempt, launch, facts}) | unique | length) > 1
        or (map(.answer | select(. != null)) | unique | length) > 1)
      then "the attempt, launch, facts or answer of a saved report changed on disk"
    elif $missing != [] then $missing[]
    else
    (if any($answered.reports[]; .answer == null) then "a report still has no answer" else empty end),
    (if $case == "replaced" and $end.pod == $pod then "the pod was not replaced after its report had an answer" else empty end),
    (if any($end.reports[]?; which == ($saved | which) and .answer == null) then "the report has no answer on the new pod" else empty end),
    if $case == "refused" then
      (if ($t.worker | length) != ($refusals | length)
        then "the worker was told \($t.worker | length) times of \($refusals | length) refused reports, want once for each" else empty end),
      (if ([$refusals[].said | reason] | sort) != ([$t.worker[] | told_reason] | sort)
        then "a text about the refusal does not give Dispatch\u0027s reason, expected codes \([$refusals[].said.code] | join(", "))" else empty end)
    else
      (if $reason != null then "the disk has a refusal of the report, \($reason.code)" else empty end),
      ($a | map(select(.receipt != null))) as $receipts |
      (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports, want one" else empty end),
      (if any($observed[]; .facts != $saved.facts) or any($answers[]; which == ($saved | which) and .facts != $saved.facts)
        then "Dispatch has other facts than the report that was saved" else empty end),
      (if $counted and $matched[0].report < 2 and all($answers[]; which != ($saved | which))
        then "the report was not sent again after its answer was lost" else empty end),
      ($observed[] |
        (if .status | IN("accepted", "applied") | not then "Dispatch has the report as \(.status)" else empty end),
        (if .id != $saved.attempt or .from != $saved.launch
          then "the receipt is from launch \(.from) of \(.id), and the report from another" else empty end)),
      (if any($answers[]; which == ($saved | which)
          and (.said as $said | ($said.status? | IN("accepted", "applied") | not) or all($receipts[]; .receipt != $said.id)))
        then "the answer on the disk is not the receipt that Dispatch has" else empty end),
      (if any($a, $l; map({id, launches}) != ($d | map({id, launches}))) then "an agent started again for work that was done" else empty end),
      (if ($l | map(.receipt)) != ($a | map(.receipt)) or ($counted and ($a | map(.receipt)) != ($d | map(.receipt)))
        then "the receipt changed after the first answer" else empty end)
    end end end'
}

self_test() {
  local faults=0 each
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  # report KEY ANSWER: a report of launch 1 of the attempt a, with the answer of Dispatch or null. Its key is all that
  # it says.
  report() { jq -cn --arg key "$1" --arg answer "$2" '{key: $key, attempt: "a", launch: 1, facts: [$key], answer: (if $answer == "null" then null else $answer end)}'; }
  local another='{"id":"b","launches":1,"receipt":null}'
  local waits unsent='[{"id":"a","launches":1,"receipt":null}]' counts='[{"id":"a","launches":1,"receipt":"r","from":1,"status":"applied","facts":["k"]}]'
  local no='{"code":"REPORT_INVALID","error":"no head"}' taken='{"id":"r","status":"applied"}'
  waits=$(report k null)
  # put FILE... TEXT: writes the text into each file.
  put() {
    local file
    for file in "${@:1:$#-1}"; do printf '%s' "${!#}" >"$work/$file.json"; done
  }
  good() {
    put before during "$unsent"
    put disk-before disk-during '{"pod":"p","agent":true,"reports":['"$waits"']}'
    put disk-after disk-end '{"pod":"p","agent":true,"reports":[]}'
    put after later "$counts"
    put told '{"worker":[]}'
    put seen held null
    put matched '{"pod":2,"report":1}'
    case $1 in
      lost-answer)
        put during "$counts"
        put matched '{"report":2}'
        ;;
      killed) put disk-during '{"pod":"p","agent":false,"reports":['"$waits"']}' ;;
      refused)
        put after later "$unsent"
        put seen "[$(report k "$no")]"
        put told "$(jq -cn --arg no "$no" '{worker: ["dispatch report: refused (400): \($no)"]}')"
        ;;
      replaced)
        put held '{"pod":"p","reason":"reportOwed: \"implementer a\""}'
        put disk-end '{"pod":"q","reports":[]}'
        ;;
    esac
  }
  # expect CASE WANTED-WORDS [FILE CONTENT]...: the judge says the words, or nothing where they are empty.
  expect() {
    local said of=$1 want=$2
    good "$of"
    shift 2
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/$1"
      shift 2
    done
    said=$(judge "$of" "$work")
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$of" "$want" "$said" >&2
      faults=1
    fi
  }
  local no2='{"code":"REPORT_DENIED","error":"wrong repository"}'
  local longer='{"code":"REPORT_INVALID","error":"no head on branch"}'
  local punct='{"code":"REPORT_INVALID","error":"bad } branch\n\"one\""}'
  local why="does not give Dispatch's reason" first='dispatch report: refused (400): '
  local prompt='A report that you saved was refused. The answer has the status 400: '
  told() { jq -cn --args '{worker: $ARGS.positional}' "$@"; }
  local both
  both="[$(report k "$no"),$(report l "$no2")]"
  expect refused "$why" told.json "$(told "$first$no"$'\n'"dispatch report: refused (unknown): $no2")"
  local changed during
  for changed in '.facts = ["other"]' '.launch = 2' '.attempt = "b"'; do
    during=$(jq -c "$changed" <<<"$waits")
    expect killed "changed on disk" disk-during.json '{"pod":"p","agent":false,"reports":['"$during"']}' seen.json "[$waits,$during]"
  done
  expect killed "changed on disk" seen.json "[$waits,$(report k "$taken" | jq -c '.launch = 2')]"
  expect killed "changed on disk" seen.json "[$waits,$(report k "$taken" | jq -c '.attempt = "b"')]"
  expect killed "changed on disk" seen.json "[$waits,$(report k "$taken" | jq -c '.facts = ["other"]')]"
  expect refused "changed on disk" seen.json "[$(report k "$no"),$(report k "$no2")]"
  expect refused "" seen.json "[$waits,$(report k "$no"),$(report k "$no")]"
  expect lost-answer "" seen.json "[$waits,$(report k "$taken")]"
  expect refused "" seen.json "$both" told.json "$(told "$prompt$no2" "$first$no")"
  expect refused "$why" seen.json "$both" told.json "$(told "$first$no" "$prompt$no")"
  expect refused "$why" seen.json "$both" told.json "$(told "$prompt$no2" "$first$no2")"
  expect refused "$why" seen.json "[$(report k "$no"),$(report l "$longer")]" told.json "$(told "$first$longer" "$prompt$longer")"
  expect refused "" seen.json "[$(report k "$punct")]" told.json "$(told "$prompt$punct"$'\n\nThe report is still in the file `x`. Do not do the work again.')"
  expect refused "" told.json "$(told $'{"saved":true}\n'"$first$no"$'\n')"
  expect refused "$why" told.json "$(told "$first$no2"$'\n'"$no")"
  expect refused "$why" told.json "$(told "$first"'not JSON'"$no")"
  expect refused "$why" told.json "$(told "$first$no$no2")"
  expect refused "$why" told.json "$(told "$first$no2"$'\n'"$first$no")"
  expect refused "$why" told.json "$(told "dispatch report: refused (unknown): $no")"
  expect refused "$why" told.json "$(told "$first"'{"code":"no head","error":"REPORT_INVALID"}')"
  expect refused "$why" told.json "$(told "$first"'{"code":"REPORT_INVALID","error":"unexpected","context":"no head"}')"
  expect killed "Dispatch has other facts" after.json "${counts/'"facts":["k"]'/'"facts":["wrong"]'}" later.json "${counts/'"facts":["k"]'/'"facts":["wrong"]'}"
  expect killed "Dispatch has other facts" later.json "${counts/'"facts":["k"]'/'"facts":["changed"]'}"
  expect lost-answer "Dispatch has other facts" during.json "${counts/'"facts":["k"]'/'"facts":["earlier"]'}"
  expect lost-answer "from launch 2" during.json "${counts/'"from":1'/'"from":2'}"
  expect lost-answer "as historical" during.json "${counts/applied/historical}"
  expect lost-answer "UNKNOWN the status" during.json "$(jq -c 'del(.[0].from)' <<<"$counts")"
  expect lost-answer "UNKNOWN the status" during.json "$(jq -c 'del(.[0].status)' <<<"$counts")"
  expect lost-answer "UNKNOWN the facts" during.json "$(jq -c 'del(.[0].facts)' <<<"$counts")"
  expect killed "UNKNOWN the facts" later.json "$(jq -c 'del(.[0].facts)' <<<"$counts")"
  for each in through other lost-answer killed refused replaced; do
    expect "$each" ""
    expect "$each" "UNKNOWN the fault met no request" matched.json '{"pod":2,"report":0}'
  done
  expect through "Dispatch has 0 reports" later.json "$unsent"
  expect other "a report did not count" later.json "${counts/applied/historical}"
  expect through "a report did not count" later.json "${counts/'"launches":1'/'"launches":2'}"
  for each in through other; do expect "$each" "an agent started again" later.json "${counts%]},$another]"; done
  for each in lost-answer killed replaced; do
    expect "$each" "an agent started again for work" later.json "${counts%]},$another]"
    expect "$each" "an agent started again while" during.json "${unsent%]},$another]" after.json "${counts%]},$another]" later.json "${counts%]},$another]"
  done
  expect lost-answer "an agent started again while" during.json "${counts/'"launches":1'/'"launches":2'}"
  expect replaced "the pod was replaced while" disk-during.json '{"pod":"q","reports":[]}' held.json null
  expect killed "an agent started again while" during.json '[{"id":"a","launches":2,"receipt":null}]'
  expect replaced "UNKNOWN the ID of the pod" disk-during.json '{"reports":['"$waits"']}'
  expect killed "UNKNOWN the ID of the pod" disk-after.json '{"pod":null,"reports":[]}'
  expect killed "UNKNOWN the saved report" disk-during.json '{"pod":"p","agent":false,"reports":[]}'
  expect killed "UNKNOWN the saved report" disk-during.json '{"pod":"p","agent":false,"reports":['"${waits/'"launch":1'/'"launch":2'}"']}'
  expect refused "UNKNOWN the pod changed during" disk-during.json '{"pod":"q","reports":['"$waits"']}'
  expect killed "UNKNOWN the fault did not keep" during.json "$counts"
  expect lost-answer "UNKNOWN Dispatch did not take" during.json "$unsent"
  expect killed "UNKNOWN the status" after.json '[{"id":"a","launches":1,"receipt":"r","from":1}]'
  expect killed "UNKNOWN the status" after.json '[{"id":"a","launches":1,"receipt":"r","status":"applied"}]'
  expect killed "UNKNOWN the agent program did not end" disk-during.json '{"pod":"p","agent":true,"reports":['"$waits"']}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"p","reason":"reportOwed: nobody"}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"p","reason":"reportOwed: \"tester b\""}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"q","reason":"reportOwed: \"implementer a\""}'
  expect replaced "" held.json '{"pod":"p","reason":"reportOwed: \"tester b\",\"implementer a\""}'
  expect replaced "UNKNOWN which came first" disk-after.json '{"pod":"q","reports":[]}'
  expect replaced "UNKNOWN the pod after the answer" disk-end.json '{"pod":"q"}'
  expect refused "UNKNOWN nobody saw" seen.json "[$(report k null)]"
  expect refused "UNKNOWN nobody saw" seen.json "[$(report l "$no")]"
  expect refused "UNKNOWN what the worker was told" told.json '{}'
  expect killed "a report still has no answer" disk-after.json '{"pod":"p","reports":['"$waits"']}'
  expect replaced "was not replaced after" disk-end.json '{"pod":"p","reports":[]}'
  expect replaced "no answer on the new pod" disk-end.json '{"pod":"q","reports":['"$waits"']}'
  expect refused "worker was told 0 times of 1" told.json '{"worker":[]}'
  expect refused "" seen.json "[$(report k "$no"),$(report l "$no")]" told.json "$(told "$first$no" "$prompt$no")"
  expect refused "does not give Dispatch's reason" told.json '{"worker":["REPORT_INVALID"]}'
  expect refused "does not give Dispatch's reason" told.json '{"worker":["no head"]}'
  expect killed "the disk has a refusal" seen.json "[$(report k "$no")]"
  expect killed "Dispatch has 2 reports" after.json "${counts%]},${counts#[}"
  expect killed "Dispatch has other facts" seen.json "[$(report l "$taken" | jq -c '.key = "k"')]"
  expect lost-answer "was not sent again" matched.json '{"report":1}'
  expect lost-answer "" matched.json '{"report":1}' seen.json "[$(report k "$taken")]"
  expect killed "as historical" later.json "${counts/applied/historical}"
  expect killed "from launch 2" after.json "${counts/'"from":1'/'"from":2'}"
  expect lost-answer "is not the receipt that Dispatch has" seen.json "[$(report k '{"id":"s","status":"applied"}')]"
  expect killed "started again for work that was done" later.json "${counts/'"launches":1'/'"launches":2'}"
  expect lost-answer "the receipt changed" after.json "${counts/'"r"'/'"s"'}" later.json "${counts/'"r"'/'"s"'}"
  expect killed "the receipt changed" later.json "${counts/'"r"'/'"s"'}"
  printf '{"attempts":[{"id":"a","definition":{"role":"implementer"},"launches":[{"number":1}],"report":{"id":"r","launch":1,"status":"applied","summary":"s","commit":"c1","pull_request":{"number":3}}},
    {"id":"t","definition":{"role":"tester"},"launches":[],"report":null}]}' >"$work/workflow.json"
  if [ "$(work_of "$work/workflow.json" | jq -c .)" != '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"applied","facts":["s","","c1",3]}]' ]; then
    printf 'FAIL self-test, the implementer of an answer of Dispatch: %s\n' "$(work_of "$work/workflow.json" | jq -c .)" >&2
    faults=1
  fi
  same() {
    [ "$2" = "$3" ] || {
      printf 'FAIL self-test, %s: want %s, got %s\n' "$1" "$3" "$2" >&2
      faults=1
    }
  }
  local faulted='[{"requests":4,"same":1},{"requests":2,"same":2},{"requests":0,"same":0}]'
  same "what the fault met" "$(matched_in 'pod report' <<<"$faulted" | jq -c .)" '{"pod":4,"report":2}'
  local claude='{"agent":"a","program":"claude-code"}' codex='{"agent":"b","program":"codex"}' other='{"agent":"c","program":"omp"}'
  same "Claude Code" "$(program_in 'b a' <<<"[$codex,$claude,$other]")" claude-code
  same "another program" "$(program_in 'b' <<<"[$codex,$claude]")" codex
  same "no program" "$(program_in 'b' <<<"[$claude]")" ''
  said() { jq -cn --arg kind "$1" --arg id "$2" --arg text "$3" '{$kind, $id, $text}'; }
  local ask refusal='A report that you saved was refused. The answer has the status 400: {"code":"X"}'
  ask=$(said call 1 '{"command":"dispatch task start"}')
  start() { if got_task <<<"[$1]"; then echo yes; else echo no; fi; }
  same "a task" "$(start "$ask,$(said result 1 'Do it.')")" yes
  same "a refused start" "$(start "$ask,$(said result 1 'dispatch task start: wait: x')")" no
  same "a file with the command in it" "$(start "$(said call 1 '{"content":"dispatch task start"}'),$(said result 1 'Written.')")" no
  same "a refused start, with its exit code" "$(start "$ask,$(said result 1 $'Exit code 1\ndispatch task start: no task is ready')")" no
  same "the result of another command" "$(start "$ask,$(said result 2 'Do it.')")" no
  same "what the worker was told" \
    "$(told_in <<<"[$(said message 1 "$refusal"),$(said answer 2 "$refusal"),$(said result 3 "$first$no"),$(said result 4 'dispatch report: saved')]" | jq -c .)" \
    "$(told "$refusal" "$first$no" | jq -c .)"
  local holds='{"msg":"supervise: the pod of this update round is held; the replacement waits","pod":"p","reportOwed":["implementer a","tester b"]}'
  same "why the pod stays" "$(held_in p <<<"[$holds,{\"msg\":\"x\",\"pod\":\"p\"}]" | jq -r .reason)" 'reportOwed: "implementer a","tester b"'
  same "nobody owes a report" "$(held_in p <<<"[$holds,$(jq -c 'del(.reportOwed)' <<<"$holds")]" | jq -r .reason)" 'reportOwed: nobody'
  same "another pod" "$(held_in q <<<"[$holds]")" null
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
control='' hold=900
case $case in
  through | other) control=yes ;;
  lost-answer) hold=120 ;;
  killed | refused | replaced) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ "$program" = claude-code ] || unknown "only the conversations of claude-code can be read, not those of $program"
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
hold=${AGENT_REPORT_HOLD:-$hold}

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
work_now() {
  staging read "$issue" work >"$dir/workflow.json" || return 1
  agents=$(jq -r '[.attempts[] | select(.definition.role == "implementer") | .launches[].agent_key // empty] | unique | join(" ")' "$dir/workflow.json")
  work_of "$dir/workflow.json" >"$1"
}
staging() { env STAGING_RUN_MANIFEST="$dir/manifest.json" "$AGENT_STAGING" "$@"; }
# within SECONDS WHAT COMMAND...: repeats the command until it succeeds.
within() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 5
  done
  printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}
on() {
  faulty=yes
  local order orders=() report="^PUT /api/v2/issues/$issue/runs/[^/?]+/reports([?]|\$)"
  case $case in
    through | other) rules='pod daemon report' orders=('count --from pod' 'count --from daemon' 'count --match') ;;
    lost-answer) rules=report orders=('lose-answer --match') ;;
    *) rules='pod report' orders=('refuse --from pod' 'refuse --match') ;;
  esac
  for order in "${orders[@]}"; do
    read -ra order <<<"$order"
    [ "${order[-1]}" != --match ] || order+=("$report")
    staging on "$issue" dispatch "${order[@]}" || unknown "the fault did not start"
  done
  [ "$case" != other ] || staging on "$issue" dispatch refuse --instead NOBODY-1 || unknown "the fault did not start"
}
program_now() { staging read "$issue" agents | program_in "$agents"; }
works() { work_now "$dir/before.json" && [ -n "$agents" ]; }
# Before the agent program starts, other programs run in its name.
runs() { read_program=$(program_now) && [ "$read_program" = "$program" ]; }
began() { staging read "$issue" conversation | got_task; }
# look NAME: reads the pod's disk. A report leaves it when nobody needs it any more, so seen.json keeps each one.
look() {
  local saved running
  saved=$(staging read "$issue" saved) && running=$(program_now) || return 1
  jq --arg running "$running" '{pod, agent: ($running == "claude-code"), reports}' <<<"$saved" >"$dir/disk-$1.json" && jq -s '[.[0][]?, .[1].reports[]] | unique' \
    "$dir/seen.json" "$dir/disk-$1.json" >"$dir/seen-now.json" && mv "$dir/seen-now.json" "$dir/seen.json"
}
saved() { look before && jq -e 'any(.reports[]; .answer == null)' "$dir/disk-before.json" >/dev/null; }
counted() { work_now "$dir/after.json" && jq -e 'any(.[]; .receipt != null)' "$dir/after.json" >/dev/null; }
answered() { look after && jq -e 'all(.reports[]; .answer != null)' "$dir/disk-after.json" >/dev/null; }
looked() { look last && { [ "$case" != refused ] || staging read "$issue" conversation | told_in >"$dir/told.json"; }; }
heard() { looked && work_now "$dir/later.json" && [[ $(judge "$case" "$dir") != *"the worker was told"* ]]; }
moved() { look end && jq -e --slurpfile before "$dir/disk-before.json" '.pod != $before[0].pod and (.reports | type) == "array"' "$dir/disk-end.json" >/dev/null; }

[ ! -e "$dir" ] || unknown "$dir is there already"
issue='' faulty='' read_program='' agents='' rules=''
finish() {
  local status=$?
  trap '' INT TERM HUP
  if [ -n "$faulty" ] && ! staging off "$issue"; then printf 'the fault is still on for %s\n' "$issue" >&2; fi
  if [ -e "$dir/manifest.json" ]; then
    timeout --signal=KILL 120 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir" --label end >/dev/null || true
    runner cleanup --abort || printf 'cleanup of the issue in %s failed\n' "$dir/manifest.json" >&2
  fi
  exit "$status"
}
trap finish EXIT

runner create --case "agent-report-$program-$case" --spec-file "$spec" || unknown "the issue was not made"
issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
runner start || unknown "the issue was not started"
within 3600 "Dispatch has the start of an implementer" works || unknown "no implementer started"
# A control has no fault for this issue, so it counts from here. A fault comes after the agent has read its task, which it
# reads from Dispatch.
[ -z "$control" ] || on
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
within 900 "the implementer has its task" began || unknown "the implementer did not get its task"
[ -n "$faulty" ] || on
for file in during after disk-before disk-during disk-after disk-end seen held told; do
  printf null >"$dir/$file.json"
done
if [ -n "$control" ]; then
  within 3600 "Dispatch has the report" counted || true
  sleep 120
else
  within 3600 "a report is saved and has no answer" saved || unknown "the agent saved no report during the fault"
  if [ "$case" = killed ]; then staging "do" "$issue" kill agent >/dev/null || unknown "the agent program was not ended"; fi
  sleep "$hold"
  work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
  look during || unknown "the pod's disk cannot be read"
  if [ "$case" = replaced ]; then staging read "$issue" log | held_in "$(jq -r .pod "$dir/disk-during.json")" >"$dir/held.json" || unknown "nobody can read why the pod stays"; fi
fi
staging met "$issue" | matched_in "$rules" >"$dir/matched.json" || unknown "nobody can read which requests the fault met"
printf '   the fault met %s\n' "$(jq -c . "$dir/matched.json")"
staging off "$issue" || unknown "the fault did not end"
faulty=''
if [ -z "$control" ]; then
  within 900 "every saved report has its answer" answered || true
  work_now "$dir/after.json" || unknown "Dispatch cannot be read after the fault"
  if [ "$case" = replaced ]; then within 1800 "the pod is replaced" moved || true; fi
  end=$((SECONDS + 120))
  while [ "$SECONDS" -lt "$end" ]; do
    looked || true
    sleep 5
  done
  if [ "$case" = refused ]; then within 900 "each refusal was told" heard || true; fi
  looked || unknown "nobody can read the pod's disk or what the worker was told"
fi
work_now "$dir/later.json" || unknown "Dispatch cannot be read after the fault"

wrong=$(judge "$case" "$dir") || unknown "the observations cannot be read"
case $wrong in
  '')
    if [ -n "$control" ]; then
      printf 'ok %s %s\n' "$program" "$case"
    else
      printf 'ok %s %s, with the fault for %s seconds\n' "$program" "$case" "$hold"
    fi
    ;;
  UNKNOWN*) unknown "$program $case: ${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL %s %s\n%s\n' "$program" "$case" "$wrong" >&2
    exit 1
    ;;
esac
