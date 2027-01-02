#!/usr/bin/env bash
# shellcheck disable=SC2329 # within and soon call the helpers
# One case of "a message reaches a real agent once" on a copy of the whole system or on staging.
#
#   agent-messages.sh --program omp|claude-code --case CASE --spec-file FILE --run-dir DIR
#   agent-messages.sh --self-test
#
# CASE is cut-before, cut-after, envoy-agent-killed, model-error, model-error-body, model-error-refused,
# after-last-request, turn-cancelled or not-running; the guide scripts/e2e/docs/agent-messages.md says what each does.
# after-last-request takes the text agent-messages-texts/after-last.md, and each other case
# agent-messages-texts/message.md. Only the conversations of Oh My Pi and of Claude Code can be read.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings. turn-cancelled
# writes as a person in Dispatch's live view, with agent-view-person.ts and its AGENT_VIEW_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

# judge CASE DIR MARK SECOND: what is wrong in the files of DIR, or nothing. before.json and held.json are the
# conversation at two moments of the case, last.json at its end, told.json the architect's conversation or null, met.json
# what the fault met, refused.json what it had met when the run ended it, and moments.json the times and names that the
# run noted.
judge() {
  local file files=()
  for file in before held last told met refused moments; do files+=(--slurpfile "$file" "$2/$file.json"); done
  jq -rn --arg case "$1" --arg mark "$3" --arg second "$4" "${files[@]}" '
    def marked($word): .kind == "message" and (.text // "" | contains($word));
    def failed: .kind == "answer" and (.text // "" | startswith("API Error:"));
    def acts: .kind == "call" or (.kind == "answer" and (failed | not));
    def places($word): [range(length) as $n | select(.[$n] | marked($word)) | $n];
    def once($said; $word; $what):
      ($said | places($word)) as $at |
      if $at == [] then "\($what) is not in the conversation"
      elif ($at | length) > 1 then "\($what) is \($at | length) times in the conversation"
      elif any($said[$at[0] + 1:][]; acts) | not then "the model did nothing after \($what)"
      else "" end;
    def first_of: map(select(. != "")) | map(select(startswith("UNKNOWN") | not)) as $faults | if $faults == [] then .[0] // "" else $faults | join("\n") end;
    def single($said; $where): ($said | places($mark) | length) as $times |
      if $times == 0 then "the message is not in the conversation \($where)"
      elif $times > 1 then "the message is \($times) times in the conversation \($where)"
      else "" end;
    def both($said): [once($said; $mark; "the message"), once($said; $second; "the second message")] | map(select(. != "")) | join("\n");
    $last[0] as $said | $moments[0] as $at | ([$met[0][]?.requests] | add // 0) as $met_count |
    ($said | places($mark)) as $marks |
    if $case == "cut-before" then
      if $met_count == 0 then "UNKNOWN the cut met no connection of the pod"
      elif any($held[0][]; marked($mark)) then "UNKNOWN the message was in the conversation before the cut ended"
      elif any($held[0][]; .kind == "result" and .id == $at.sleep) then "UNKNOWN the command of 100 seconds ended before the cut did"
      else once($said; $mark; "the message") end
    elif $case == "cut-after" then
      if $met_count == 0 then "UNKNOWN the cut met no connection of the pod"
      elif any($before[0][]; marked($mark)) then "UNKNOWN the message was in the conversation before the cut"
      elif any($held[0][]; marked($mark)) | not then "UNKNOWN the message was not in the conversation when the cut ended"
      else once($said; $mark; "the message") end
    elif $case == "envoy-agent-killed" then
      if any($before[0][]; marked($mark)) then "UNKNOWN the message was in the conversation before envoy-agent ended"
      else both($said) end
    elif $case == "model-error" then
      (first(range($said | length) as $n | select($said[$n] | failed and .at >= $at.said) | $n) // null) as $fail |
      (if $fail != null or any($said[]; failed) then 0 else ($met[0][0].last // -40) + 40 end) as $hidden |
      if $met_count == 0 then "UNKNOWN the fault met no request to the model"
      elif $fail == null and $hidden < $at.said then "UNKNOWN no request to the model failed after the message was written"
      else once($said; $mark; "the message") as $one |
        if $one != "" then $one
        elif any($said[([$marks[0], $fail] | max) + 1:][]; acts and .at >= $hidden) | not then "the model gave no answer after the message and the failed request"
        else "" end
      end
    elif $case == "model-error-body" then
      ([range($said | length) as $n | select($said[$n] | failed and .at >= $at.said) | $n] | last) as $fail |
      if $met_count == 0 then "UNKNOWN the fault met no request to the model"
      else once($said; $mark; "the message") as $one |
        if $one != "" then $one
        elif any($said[([$marks[0], $fail] | max) + 1:][]; acts and .at >= $met[0][0].first) | not then "the model gave no answer after the message and the failed request"
        else "" end
      end
    elif $case == "model-error-refused" then
      ($refused[0] + $met[0]) as $all | ($all | map(select(.action == "status")) | first) as $fault | ($all | map(select(.action == "count")) | first) as $seen |
      if ($fault.requests // 0) == 0 then "UNKNOWN the fault met no request to the model"
      elif $at.failed == null then "UNKNOWN the agent did not fail while its requests were refused"
      else [
        single($held[0]; "of the failed agent"),
        (if $told[0] == null then "UNKNOWN nobody can read the conversation of the architect" else
          ([$told[0][] | select(.kind == "message" and .at >= $at.said and (.text // "" | contains("worker-died") and contains("implementer")))] | length) as $times |
          if $times == 0 then "the architect was not told that the agent failed"
          elif $times > 1 then "the architect was told \($times) times that the agent failed"
          else "" end end),
        (if $at.started == null then "UNKNOWN the agent did not start again" else
          single($said; "after the restart") as $one |
          if $one != "" then $one
          elif any($said[$marks[0] + 1:][]; acts and .at >= $at.failed) | not then "the model did nothing after the restart"
          elif $seen == null then "UNKNOWN nobody counted the requests after the restart"
          elif $seen.requests == 0 then "no request to the model after the restart held the message"
          elif $seen.most > $fault.most then "the request to the model after the restart held the message more often than the refused one, \($seen.most) times and \($fault.most)"
          else "" end end)
      ] | first_of end
    elif $case == "after-last-request" then
      (first(range($said | length) as $n | select($said[$n] | .kind == "result" and (.text // "" | contains("last-42"))) | $n) // null) as $out |
      (if $out == null then null else first(range($out + 1; $said | length) as $n | select($said[$n].kind == "answer") | $n) // null end) as $end |
      if $met_count == 0 then "UNKNOWN the delay met no request to the model with last-42"
      elif $out == null then "UNKNOWN no command printed last-42"
      elif $end == null then "UNKNOWN the request with last-42 has no answer"
      elif $at.said - $at.met > 50 then "UNKNOWN the message was written after the delay had ended"
      elif any($said[$end + 1:][]; .kind == "call" and .at == $said[$end].at) then "UNKNOWN the request with last-42 was answered with a call"
      elif any($marks[]; . < $end) then "UNKNOWN the message was in the conversation before the answer of the request with last-42"
      else once($said; $mark; "the message") end
    elif $case == "turn-cancelled" then
      (first($said[] | select(acts and .at >= $at.stop and .at < $at.said2)) // null) as $early |
      if $marks != [] and any($said[$marks[0] + 1:][]; acts and .at < $at.stop_asked) then "UNKNOWN the model read the message before the stop"
      elif $early != null then "a turn began \($early.at - $at.stop | floor) seconds after the stop, before the person wrote again"
      else both($said) end
    elif $case == "not-running" then
      if $at.pod_after == null then "the pod of the issue did not come back"
      elif $at.pod_after == $at.pod_before then "UNKNOWN the pod was not replaced"
      elif $at.running then "UNKNOWN the agent ran again before the message was written"
      else once($said; $mark; "the message") end
    else "UNKNOWN no judge knows the case \($case)" end'
}

# open_sleep NOW: the ID of the command "sleep 100 # N" in the conversation on stdin that runs for 5 to 40 seconds now.
open_sleep() {
  jq -e --argjson now "$1" '[.[] | select(.kind == "result").id] as $ended
    | [.[] | select(.kind == "call" and (.id | IN($ended[]) | not) and ($now - .at | . >= 5 and . <= 40)
        and ((.text | fromjson? // {}) | .command? // "" | tostring | test("^\\s*sleep 100\\s*(#\\s*[0-9]+\\s*)?$")))]
    | last | .id // empty'
}

# in_task ISSUE WORD: the pattern of WORD in a request to the model of the implementer, after the text of its task. A
# request of the architect, which can read the message in Dispatch, does not match.
in_task() { printf '%s(?<= of %s as implementer\\.[\\s\\S]*%s)' "$2" "$1" "$2"; }

self_test() {
  local work faults=0 found reading
  work=$(mktemp -d)
  # expect CASE WANT [FILE JSON]...: with the files of the good run of CASE but for these, the judge says WANT.
  expect() {
    local case=$1 want=$2 said
    shift 2
    rm -rf "$work/run"
    cp -r "$work/good" "$work/run"
    [ ! -d "$work/$case" ] || cp "$work/$case"/* "$work/run/"
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/run/$1.json"
      shift 2
    done
    said=$(judge "$case" "$work/run" mark-1 second-1)
    [ "$said" = "$want" ] || { printf 'FAIL self-test %s: want "%s", got "%s"\n' "$case" "$want" "$said" >&2; faults=1; }
  }
  files() {
    local into=$work/$1
    shift
    mkdir -p "$into"
    while [ $# -gt 0 ]; do printf '%s' "$2" >"$into/$1.json"; shift 2; done
  }
  local call='{"at":1,"id":"c","kind":"call","text":"{\"command\":\"sleep 100 # 1\"}"}'
  local ended='{"at":101,"id":"c","kind":"result","text":"(no output, exit code 0)"}'
  local message='{"at":5,"kind":"message","text":"read this: mark-1"}' answer='{"at":102,"kind":"answer","text":"mark-1"}'
  local second='{"at":103,"kind":"message","text":"and this: second-1"}' answer2='{"at":115,"kind":"answer","text":"second-1"}'
  local failed='{"at":30,"kind":"answer","text":"API Error: 400 a fault answers 400"}'
  files good before "[$call]" held "[$call]" last "[$call,$ended,$message,$answer,$second,$answer2]" told null met '[{"requests":1}]' refused '[]' \
    moments '{"sleep":"c","said":20,"stop_asked":24,"stop":25,"said2":110,"met":18,"pod_before":"u","pod_after":"v","running":false}'

  expect cut-before ""
  expect cut-before "UNKNOWN the cut met no connection of the pod" met '[{"requests":0}]'
  expect cut-before "UNKNOWN the cut met no connection of the pod" met '[]'
  expect cut-before "UNKNOWN the message was in the conversation before the cut ended" held "[$call,$message]"
  expect cut-before "UNKNOWN the command of 100 seconds ended before the cut did" held "[$call,$ended]"
  expect cut-before "the message is not in the conversation" last "[$call,$ended,$answer]"
  expect cut-before "the message is 2 times in the conversation" last "[$call,$message,$answer,$message,$answer]"
  expect cut-before "the model did nothing after the message" last "[$call,$ended,$answer,$message]"
  expect cut-before "the model did nothing after the message" last "[$call,$ended,$message,$failed]"

  files cut-after held "[$call,$ended,$message]"
  expect cut-after ""
  expect cut-after "UNKNOWN the cut met no connection of the pod" met '[{"requests":0}]'
  expect cut-after "UNKNOWN the message was in the conversation before the cut" before "[$call,$message]"
  expect cut-after "UNKNOWN the message was not in the conversation when the cut ended" held "[$call,$ended]"
  expect cut-after "the message is 2 times in the conversation" last "[$call,$ended,$message,$answer,$message,$answer]"
  expect cut-after "the message is not in the conversation" last "[$call,$ended,$answer]"

  expect envoy-agent-killed ""
  expect envoy-agent-killed "UNKNOWN the message was in the conversation before envoy-agent ended" before "[$call,$message]"
  expect envoy-agent-killed "the second message is not in the conversation" last "[$call,$ended,$message,$answer]"
  expect envoy-agent-killed "the message is 2 times in the conversation" last "[$call,$message,$ended,$message,$answer,$second,$answer2]"
  expect envoy-agent-killed "the message is not in the conversation"$'\n'"the second message is not in the conversation" last "[$call,$ended,$answer]"
  expect envoy-agent-killed "the model did nothing after the second message" last "[$call,$ended,$message,$answer,$second]"

  local early_failure='{"at":10,"kind":"answer","text":"API Error: 400 a fault answers 400"}'
  files model-error last "[$call,$ended,$failed,$message,$answer]"
  expect model-error ""
  expect model-error "" last "[$call,$ended,$message,$failed,$answer]"
  expect model-error "UNKNOWN the fault met no request to the model" met '[{"requests":0}]'
  expect model-error "UNKNOWN no request to the model failed after the message was written" last "[$call,$ended,$message,$answer]"
  expect model-error "UNKNOWN no request to the model failed after the message was written" last "[$call,$early_failure,$message,$answer]"
  expect model-error "" last "[$call,$ended,$message,$answer]" met '[{"requests":1,"last":19}]'
  expect model-error "UNKNOWN no request to the model failed after the message was written" last "[$call,$ended,$message,$answer]" met '[{"requests":1,"last":-21}]'
  expect model-error "UNKNOWN no request to the model failed after the message was written" last "[$call,$early_failure,$message,$answer]" met '[{"requests":1,"last":19}]'
  expect model-error "the model gave no answer after the message and the failed request" last "[$call,$ended,$message,$answer]" met '[{"requests":1,"last":63}]'
  expect model-error "the model did nothing after the message" last "[$call,$ended,$message,$failed]"
  expect model-error "the model gave no answer after the message and the failed request" last "[$call,$ended,$message,$answer,$failed]"
  expect model-error "the message is 2 times in the conversation" last "[$call,$ended,$failed,$message,$answer,$message]"
  expect model-error "the message is not in the conversation" last "[$call,$ended,$failed,$answer]"

  files model-error-body last "[$call,$ended,$message,$failed,$answer]" met '[{"action":"status","requests":1,"first":30,"most":1}]'
  expect model-error-body ""
  expect model-error-body "" last "[$call,$ended,$message,$answer]"
  expect model-error-body "UNKNOWN the fault met no request to the model" met '[{"action":"status","requests":0,"first":null,"most":0}]'
  expect model-error-body "the model did nothing after the message" last "[$call,$ended,$message,$failed]"
  expect model-error-body "the model gave no answer after the message and the failed request" last "[$call,$ended,$message,$answer,$failed]"
  expect model-error-body "the model gave no answer after the message and the failed request" last "[$call,$ended,$message,$answer]" \
    met '[{"action":"status","requests":1,"first":103,"most":1}]'
  expect model-error-body "the message is 2 times in the conversation" last "[$call,$ended,$message,$failed,$answer,$message]"
  expect model-error-body "the message is not in the conversation" last "[$call,$ended,$failed,$answer]"

  local notice='{"at":32,"kind":"message","text":"worker-died on T-1 {\"kind\":\"worker-died\",\"role\":\"implementer\"}"}'
  local other='{"at":32,"kind":"message","text":"worker-died on T-1 {\"kind\":\"worker-died\",\"role\":\"tester\"}"}'
  local noted='"said":20,"failed":31' seen='{"action":"count","requests":1,"most":1}' refused='{"action":"status","requests":2,"most":1}'
  files model-error-refused held "[$call,$ended,$message,$failed]" last "[$call,$ended,$message,$failed,$answer]" told "[$notice]" \
    met "[$seen]" refused "[$refused]" moments "{$noted,\"started\":50}"
  expect model-error-refused ""
  expect model-error-refused "UNKNOWN the fault met no request to the model" met '[{"action":"status","requests":0,"most":0}]' refused '[]'
  expect model-error-refused "UNKNOWN the agent did not fail while its requests were refused" met "[$refused]" refused '[]' moments '{"said":20}'
  expect model-error-refused "the message is not in the conversation of the failed agent" held "[$call,$ended]"
  expect model-error-refused "the message is 2 times in the conversation of the failed agent" held "[$call,$ended,$message,$message,$failed]"
  expect model-error-refused "UNKNOWN nobody can read the conversation of the architect" told null
  expect model-error-refused "the architect was not told that the agent failed" told "[$other]"
  expect model-error-refused "the architect was not told that the agent failed" told "[${notice/32/12}]"
  expect model-error-refused "the architect was told 2 times that the agent failed" told "[$notice,$notice]"
  expect model-error-refused "UNKNOWN the agent did not start again" moments "{$noted}"
  expect model-error-refused "the architect was not told that the agent failed" told '[]' moments "{$noted}"
  expect model-error-refused "the message is not in the conversation after the restart" last "[$call,$ended,$answer]"
  expect model-error-refused "the message is 2 times in the conversation after the restart" last "[$call,$ended,$message,$failed,$message,$answer]"
  expect model-error-refused "the model did nothing after the restart" last "[$call,$ended,$message,$failed]"
  expect model-error-refused "UNKNOWN nobody counted the requests after the restart" met '[]'
  expect model-error-refused "no request to the model after the restart held the message" met "[${seen/1/0}]"
  expect model-error-refused "the request to the model after the restart held the message more often than the refused one, 2 times and 1" met "[${seen/most\":1/most\":2}]"
  expect model-error-refused "the message is not in the conversation of the failed agent"$'\n'"the architect was not told that the agent failed"$'\n'"the model did nothing after the restart" \
    held "[$call]" told '[]' last "[$call,$ended,$message,$failed]"

  local task='Work on task T-1/plan-md#implementer@1 of T-1 as implementer.\nDo it.'
  for reading in "1|$task mark-1" "2|$task mark-1 and mark-1" "0|mark-1 $task" "0|mark-1" "0|$task mark-2"; do
    found=$(IN=$(in_task T-1 mark-1) BODY=${reading#*|} bun -e 'console.log(process.env.BODY.match(new RegExp(process.env.IN, "g"))?.length ?? 0)') || found=''
    [ "$found" = "${reading%%|*}" ] || { printf 'FAIL self-test in_task in "%s": want %s, got "%s"\n' "${reading#*|}" "${reading%%|*}" "$found" >&2; faults=1; }
  done

  # shellcheck disable=SC2016
  local echo='{"at":39,"id":"e","kind":"call","text":"{\"command\":\"echo last-$((40+2))\"}"}'
  local out='{"at":40,"id":"e","kind":"result","text":"last-42\n"}' done='{"at":100,"kind":"answer","text":"Done."}'
  files after-last-request last "[$echo,$out,$done,$message,$answer]" moments '{"said":60,"met":45}'
  expect after-last-request ""
  expect after-last-request "UNKNOWN the delay met no request to the model with last-42" met '[{"requests":0}]'
  expect after-last-request "UNKNOWN no command printed last-42" last "[$echo,$done,$message,$answer]"
  expect after-last-request "UNKNOWN the request with last-42 has no answer" last "[$echo,$out,$message]"
  expect after-last-request "UNKNOWN the message was written after the delay had ended" moments '{"said":100,"met":45}'
  expect after-last-request "UNKNOWN the request with last-42 was answered with a call" last "[$echo,$out,$done,{\"at\":100,\"id\":\"x\",\"kind\":\"call\",\"text\":\"{}\"},$message,$answer]"
  expect after-last-request "UNKNOWN the message was in the conversation before the answer of the request with last-42" last "[$echo,$out,$message,$done,$answer]"
  expect after-last-request "the message is 2 times in the conversation" last "[$echo,$out,$done,$message,$answer,$message,$answer]"
  expect after-last-request "the model did nothing after the message" last "[$echo,$out,$done,$message]"
  expect after-last-request "the message is not in the conversation" last "[$echo,$out,$done]"

  local stopped='{"at":26,"id":"c","kind":"result","text":"stopped"}'
  files turn-cancelled last "[$call,$message,$stopped,$second,$answer2]"
  expect turn-cancelled ""
  expect turn-cancelled "UNKNOWN the model read the message before the stop" last "[$call,$message,{\"at\":6,\"kind\":\"answer\",\"text\":\"mark-1\"},$stopped,$second,$answer2]"
  expect turn-cancelled "a turn began 25 seconds after the stop, before the person wrote again" last "[$call,$message,$stopped,{\"at\":50,\"kind\":\"answer\",\"text\":\"mark-1\"},$second,$answer2]"
  expect turn-cancelled "a turn began 3 seconds after the stop, before the person wrote again" last "[$call,$message,$stopped,{\"at\":28,\"kind\":\"call\",\"id\":\"d\",\"text\":\"{}\"},$second,$answer2]"
  expect turn-cancelled "" last "[$call,$message,$stopped,{\"at\":30,\"kind\":\"result\",\"id\":\"c\",\"text\":\"x\"},$second,$answer2]"
  expect turn-cancelled "the message is 2 times in the conversation" last "[$call,$message,$stopped,$second,$message,$answer2]"
  expect turn-cancelled "the message is not in the conversation" last "[$call,$stopped,$second,$answer2]"
  expect turn-cancelled "the second message is not in the conversation" last "[$call,$message,$stopped,$answer2]"

  files not-running last "[$call,$message,$answer]"
  expect not-running ""
  expect not-running "the pod of the issue did not come back" moments '{"pod_before":"u","pod_after":null,"running":false}'
  expect not-running "UNKNOWN the pod was not replaced" moments '{"pod_before":"u","pod_after":"u","running":false}'
  expect not-running "UNKNOWN the agent ran again before the message was written" moments '{"pod_before":"u","pod_after":"v","running":true}'
  expect not-running "the message is 2 times in the conversation" last "[$call,$message,$answer,$message,$answer]"
  expect unknown-case "UNKNOWN no judge knows the case unknown-case"

  local sleeps='[{"at":100,"id":"a","kind":"call","text":"{\"command\":\"sleep 100 # 1\"}"},{"at":200,"id":"a","kind":"result","text":""},{"at":290,"id":"b","kind":"call","text":"{\"command\":\"sleep 100 # 2\",\"pty\":true}"},{"at":295,"id":"d","kind":"call","text":"{\"command\":\"sleep 10\"}"}]'
  for reading in '300|"b"' '291|' '340|' '210|'; do
    found=$(open_sleep "${reading%%|*}" <<<"$sleeps") || found=''
    [ "$found" = "${reading#*|}" ] || { printf 'FAIL self-test open_sleep at %s: want "%s", got "%s"\n' "${reading%%|*}" "${reading#*|}" "$found" >&2; faults=1; }
  done
  found=$(open_sleep 300 <<<'[{"at":290,"id":"b","kind":"call","text":"{\"command\":\"sleep 100\"}"}]') || found=''
  [ "$found" = '"b"' ] || { printf 'FAIL self-test open_sleep without a number: got "%s"\n' "$found" >&2; faults=1; }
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
case $case in
  cut-before | cut-after | envoy-agent-killed | model-error | model-error-body | model-error-refused | after-last-request | turn-cancelled | not-running) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
case $program in omp | claude-code) ;; *) unknown "only the conversations of omp and claude-code can be read, not those of $program" ;; esac
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
self_test >/dev/null || unknown "the judge does not see its own faults"

# keep WHAT NAME [ROLE]: writes a reading of agent-staging.ts to NAME.json.
keep() { staging read "$issue" "$1" ${3:+"$3"} >"$dir/reading.json" && mv "$dir/reading.json" "$dir/$2.json"; }
moment() { jq -c --arg key "$1" --argjson value "$2" '.[$key] = $value' "$dir/moments.json" >"$dir/moments.new" && mv "$dir/moments.new" "$dir/moments.json"; }
now() { date +%s; }
say() { staging "do" "$issue" say "$1" >/dev/null; }
sleeping() { staging read "$issue" conversation | open_sleep "$(now)" >"$dir/sleep.json"; }
has() { keep conversation now && jq -e --arg word "$1" 'any(.[]; .kind == "message" and (.text // "" | contains($word)))' "$dir/now.json" >/dev/null; }
met_one() { staging met "$issue" >"$dir/met.json" && jq -e 'any(.[]; .requests > 0)' "$dir/met.json" >/dev/null; }
look() { keep conversation last; }
settled() { "$looks" && wrong=$(judge "$case" "$dir" "$mark" "$second") && [ -z "$wrong" ]; }
# soon SECONDS WHAT COMMAND...: within, with a look each second.
soon() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 1
  done
  printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}
finish() {
  sleep 120
  "$looks" || unknown "nobody can read the conversation"
  wrong=$(judge "$case" "$dir" "$mark" "$second") || unknown "the observations cannot be read"
  conclude "$program $case" "$wrong"
  exit
}

agent_runs() {
  within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
  within 900 "the implementer runs $program" runs_again || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
}
at_work() {
  agent_runs
  within 900 "the implementer has its task" began || unknown "the implementer did not get its task"
}

# The person of turn-cancelled. On a copy of the whole system, Dispatch takes the person from a header, and gives the
# person a token of its own for the live view.
token=''
# shellcheck disable=SC2016
person_token='
  const dispatch = process.env.STAGING_RUN_DISPATCH_URL, person = process.env.STAGING_RUN_PERSON;
  const answer = await fetch(new URL("/api/v2/me/agent-tokens", dispatch), {
    method: "POST",
    headers: { "x-dispatch-user": person, origin: new URL(dispatch).origin, "content-type": "application/json", "idempotency-key": crypto.randomUUID() },
    body: JSON.stringify({ name: "agent-messages.sh", scopes: ["person"] }),
  });
  const said = await answer.json().catch(() => ({}));
  if (!said.token) { console.error(`Dispatch gave the person no token: ${answer.status} ${said.error ?? ""}`); process.exit(1); }
  process.stdout.write(said.token);'
person_login() {
  [ -z "${AGENT_VIEW_TOKEN_FILE:-}" ] || return 0
  [ "${STAGING_RUN_TARGET:-}" = scratch ] || { echo "AGENT_VIEW_TOKEN_FILE names no file of a person" >&2; return 1; }
  [ -n "${STAGING_RUN_DISPATCH_URL:-}" ] && [ -n "${STAGING_RUN_PERSON:-}" ] || { echo "STAGING_RUN_DISPATCH_URL and STAGING_RUN_PERSON are needed" >&2; return 1; }
  token=$(bun -e "$person_token")
}
view() {
  env AGENT_VIEW_DISPATCH_URL="${AGENT_VIEW_DISPATCH_URL:-$STAGING_RUN_DISPATCH_URL}" AGENT_VIEW_TOKEN_FILE="${AGENT_VIEW_TOKEN_FILE:-/dev/fd/3}" \
    bun "$root/scripts/e2e/agent-view-person.ts" "$@" 3< <(printf '%s' "$token")
}
# view_said FILE: the person's message was written, also when the view did not show its row in time.
view_said() { [[ $(<"$1") == *"does not come to the view"* ]]; }

agent_gone() {
  keep pod pod-now || return 1
  if jq -e --argjson before "$(jq .pod_before "$dir/moments.json")" '. == null or .uid != $before' "$dir/pod-now.json" >/dev/null; then return 0; fi
  staging read "$issue" agents >"$dir/agents-now.json" 2>/dev/null || return 1
  jq -e '[.[] | select(.role == "implementer")] == []' "$dir/agents-now.json" >/dev/null
}
look_pod() {
  keep pod pod-after || return 1
  moment pod_after "$(jq -c '.uid? // null' "$dir/pod-after.json")"
  keep conversation last || { jq -e '. == null' "$dir/pod-after.json" >/dev/null && echo '[]' >"$dir/last.json"; }
}
runs_again() { works_now && runs; }

met_now() { staging met "$issue" >"$dir/met.new" && mv "$dir/met.new" "$dir/met.json"; }
agent_failed() {
  keep claims claims-failed &&
    claim=$(jq -er '[.[] | select(.role == "implementer" and .state == "failed to start") | .agent] | if length == 1 then .[0] else empty end' "$dir/claims-failed.json")
}
architect_told() { keep conversation told architect && jq -e --argjson said "$(jq .said "$dir/moments.json")" 'any(.[]; .kind == "message" and .at >= $said and (.text // "" | contains("worker-died")))' "$dir/told.json" >/dev/null; }
started_again() {
  keep claims claims-started &&
    jq -e --slurpfile old "$dir/claims-failed.json" --arg claim "$claim" 'any(.[]; .agent == $claim and .state == "running" and .generation > ($old[0][] | select(.agent == $claim).generation))' "$dir/claims-started.json" >/dev/null
}
look_again() { met_now && keep conversation told architect && look; }

read_program='' agents='' wrong='' claim='' looks=look
mark=mark-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
second=second-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
first_text="Your task stays as it is. Write this word in your next answer: $mark"
second_text="Your task stays as it is. Write this second word in your next answer: $second"
begin_run "agent-messages-$program-$case"
for file in before held met refused last; do echo '[]' >"$dir/$file.json"; done
echo null >"$dir/told.json"
echo '{}' >"$dir/moments.json"

if [ "$case" = after-last-request ]; then
  at_work
  faulty=yes
  staging on "$issue" model delay:60 --from pod --times 1 --body 'last-42' || unknown "the fault did not start"
  within 5400 "the request to the model with last-42 waits" met_one || unknown "no request to the model had last-42"
  moment met "$(now)"
  say "$first_text" || unknown "the message was not written"
  moment said "$(now)"
  within 1200 "the agent has the message and acts after it" settled || true
  staging met "$issue" >"$dir/met.json" || unknown "nobody can read which requests the fault met"
  staging off "$issue" || unknown "the fault did not end"
  faulty=''
  finish
fi

at_work
within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
moment sleep "$(<"$dir/sleep.json")"

case $case in
  cut-before)
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    faulty=yes
    staging on "$issue" hub refuse || unknown "the cut did not start"
    moment cut "$(now)"
    sleep 30
    staging met "$issue" >"$dir/met.json" || unknown "nobody can read which connections the cut met"
    keep conversation held || unknown "nobody can read the conversation in the cut"
    staging off "$issue" || unknown "the cut did not end"
    faulty=''
    moment mend "$(now)"
    printf '   the cut met %s connections of the pod\n' "$(jq '[.[].requests] | add // 0' "$dir/met.json")"
    within 1200 "the agent has the message and acts after it" settled || true
    finish
    ;;
  cut-after)
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    sleep 5
    keep conversation before || unknown "nobody can read the conversation before the cut"
    faulty=yes
    staging on "$issue" hub refuse || unknown "the cut did not start"
    moment cut "$(now)"
    within 600 "the conversation has the message while the hub is cut" has "$mark" || true
    staging met "$issue" >"$dir/met.json" || unknown "nobody can read which connections the cut met"
    keep conversation held || unknown "nobody can read the conversation in the cut"
    staging off "$issue" || unknown "the cut did not end"
    faulty=''
    moment mend "$(now)"
    printf '   the cut met %s connections of the pod\n' "$(jq '[.[].requests] | add // 0' "$dir/met.json")"
    for minute in 1 2 3; do
      sleep 60
      look || unknown "nobody can read the conversation"
      printf '   %s, %s seconds after the cut: the message is %s times in the conversation\n' "$(date -u +%FT%TZ)" "$((minute * 60))" \
        "$(jq --arg mark "$mark" '[.[] | select(.kind == "message" and (.text // "" | contains($mark)))] | length' "$dir/last.json")"
    done
    within 1200 "the agent has the message and acts after it" settled || true
    finish
    ;;
  envoy-agent-killed)
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    sleep 5
    staging "do" "$issue" kill envoy-agent >"$dir/killed.json" || unknown "envoy-agent was not ended"
    moment kill "$(now)"
    keep conversation before || unknown "nobody can read the conversation after the kill"
    printf '   envoy-agent %s was ended\n' "$(jq -c . "$dir/killed.json")"
    within 900 "the message is in the conversation" has "$mark" || true
    say "$second_text" || unknown "the second message was not written"
    moment said2 "$(now)"
    within 1200 "the agent has both messages and acts after them" settled || true
    finish
    ;;
  model-error)
    faulty=yes
    staging on "$issue" model status:400:40 --from pod --times 1 || unknown "the fault did not start"
    soon 300 "a request to the model waits for its refusal" met_one || unknown "no request to the model met the fault"
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    ;;
  model-error-body)
    faulty=yes
    staging on "$issue" model status:529 --from pod --times 1 --body "$(in_task "$issue" "$mark")" || unknown "the fault did not start"
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    within 900 "the request to the model that holds the message was refused" met_one || true
    ;;
  model-error-refused)
    looks=look_again
    faulty=yes
    staging on "$issue" model status:400 --from pod --body "$(in_task "$issue" "$mark")" || unknown "the fault did not start"
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    within 900 "the request to the model that holds the message was refused" met_one || finish
    within 600 "the agent failed" agent_failed || finish
    moment failed "$(now)"
    keep conversation held || unknown "nobody can read the conversation of the failed agent"
    within 600 "the architect is told that the agent failed" architect_told || true
    staging met "$issue" >"$dir/refused.json" || unknown "nobody can read which requests the fault met"
    staging off "$issue" || unknown "the fault did not end"
    staging on "$issue" model count --from pod --times 1 --body "$(in_task "$issue" "$mark")" || unknown "the count did not start"
    if staging "do" "$issue" retry "$claim"; then printf '   %s %s is started again\n' "$(date -u +%FT%TZ)" "$claim"; fi
    if within 900 "the agent runs again" started_again; then moment started "$(now)"; fi
    within 1200 "the model gets the message and acts after it" settled || true
    keep published published || true
    finish
    ;;
  turn-cancelled)
    session=$(staging read "$issue" agents | jq -er '[.[] | select(.role == "implementer") | .conversation | strings] | first') ||
      unknown "the implementer has no session"
    person_login || unknown "the person cannot log in"
    moment said "$(now)"
    view say "$session" "$first_text" >"$dir/said.json" 2>"$dir/said.txt" &
    saying=$!
    sleep 5
    moment stop_asked "$(now)"
    if ! view stop "$session" >"$dir/stop.json" 2>"$dir/stop.txt"; then
      wait "$saying" || true
      unknown "the stop was refused: $(tail -n 1 "$dir/stop.txt")"
    fi
    moment stop "$(now)"
    printf '   the person stopped the turn: %s\n' "$(jq -c . "$dir/stop.json")"
    wait "$saying" || view_said "$dir/said.txt" || unknown "the message of the person was not written: $(tail -n 1 "$dir/said.txt")"
    sleep 90
    moment said2 "$(now)"
    view say "$session" "$second_text" >"$dir/said2.json" 2>"$dir/said2.txt" || view_said "$dir/said2.txt" ||
      unknown "the second message of the person was not written: $(tail -n 1 "$dir/said2.txt")"
    within 1200 "the agent has both messages and acts after them" settled || true
    finish
    ;;
  not-running)
    keep pod pod-before || unknown "nobody can read the pod"
    moment pod_before "$(jq -c '.uid? // null' "$dir/pod-before.json")"
    staging "do" "$issue" end-pod >/dev/null || unknown "the pod was not ended"
    moment ended "$(now)"
    soon 600 "the agent program of the ended pod is gone" agent_gone || unknown "the agent program did not end"
    # A new pod is there within seconds, so only a reading taken directly before the writing says whether
    # the agent ran again before the message was written (a pod that cannot be read yet runs no agent);
    # the reading after it is kept as evidence only.
    staging read "$issue" agents >"$dir/agents-before-said.json" 2>/dev/null || echo '[]' >"$dir/agents-before-said.json"
    say "$first_text" || unknown "the message was not written"
    moment said "$(now)"
    if jq -e 'any(.[]; .role == "implementer")' "$dir/agents-before-said.json" >/dev/null; then
      moment running true
    else
      moment running false
    fi
    staging read "$issue" agents >"$dir/agents-said.json" 2>/dev/null || true
    within 3600 "the implementer runs again" runs_again || true
    looks=look_pod
    within 1200 "the agent has the message and acts after it" settled || true
    finish
    ;;
esac

# model-error and model-error-body: the fault stands until the agent has the message.
within 1200 "the agent has the message and acts after it" settled || true
staging met "$issue" >"$dir/met.json" || unknown "nobody can read which requests the fault met"
staging off "$issue" || unknown "the fault did not end"
faulty=''
finish
