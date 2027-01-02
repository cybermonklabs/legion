# shellcheck shell=bash
# shellcheck disable=SC2154
judge_restart() {
  local file files=()
  for file in kill starts; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    def decided: .task != null or .refused == "no task is ready" or (.refused // "" | contains("the task was taken from this session: "));
    def unanswered: .refused // "" | test("timed out|credential exchange failed|cannot read the worker login");
    [$starts[0][] | select(.joined != null and .asked > $kill[0].at)] as $asked |
    (first($asked[] | select(.refused != null and (decided or unanswered | not))) // null) as $bare |
    if $bare != null then "after the end of its program the agent asked for its task, and the answer was neither the task nor a reason: \($bare.refused)"
    elif $asked == [] then "UNKNOWN the agent did not ask for its task after the end of its program"
    elif any($asked[]; decided) | not then "UNKNOWN nobody saw an answer to the agent that asked for its task after the end of its program"
    else "" end'
}

# asked_again DIR: how often the agent asked for its task after the end of its program, and in which turn it got it.
asked_again() {
  local file files=()
  for file in kill starts last; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" "$acts"'
    $kill[0].at as $at |
    $last[0] as $said |
    [$starts[0][] | select(.joined != null and .asked > $at)] as $asked |
    (first($asked[] | select(.task != null)) // null) as $got |
    [range($said | length) as $n | select(($said[$n] | .kind == "answer" and acts) and ($said[$n + 1].kind // "message") == "message") | $said[$n].at | select(. > $at)] as $ends |
    "   starts of a task after the end of the agent program: \($asked | length), and the task came in \(if $got == null then "no turn" else "turn \([$ends[] | select(. < $got.asked)] | length + 1)" end)"'
}

test_restart() {
  local refused='task start: login refused' other
  local bare='after the end of its program the agent asked for its task, and the answer was neither the task nor a reason: '
  one=restart
  files kill '{"at":100}' starts "[$(start 20 21 'do T'),$(start 120 121 'do T')]" \
    last '[{"at":90,"kind":"call","text":"{}"},{"at":110,"kind":"message","text":"go on"},{"at":120,"kind":"call","text":"{}"},{"at":130,"kind":"answer","text":"done"}]'
  expect restart ""
  in_omp restart
  expect restart "UNKNOWN the agent did not ask for its task after the end of its program" starts "[$(start 20 21 'do T')]"
  expect restart "UNKNOWN the agent did not ask for its task after the end of its program" starts "[$(start 20 21 'do T'),$(start 120 121 'do T' | jq -c '.joined = null')]"
  expect restart "" starts "[$(start 20 21 "$refused" "$refused"),$(start 120 121 'do T')]"
  for other in 'login refused' conflict 'request refused' 'HTTP 404 while reading the task' 'invalid response'; do
    expect restart "${bare}task start: $other" starts "[$(start 120 121 "task start: $other" "task start: $other"),$(start 140 141 'do T')]"
  done
  expect restart "${bare}$refused" starts "[$(start 120 121 'do T'),$(start 140 141 "$refused" "$refused")]"
  for other in 'no task is ready' 'task start: the task was taken from this session: Legion ended this start of its agent'; do
    expect restart "" starts "[$(start 120 121 "$other" "$other")]"
  done
  for other in 'task start: timed out' 'task start: credential exchange failed' 'cannot read the worker login: no file'; do
    expect restart "UNKNOWN nobody saw an answer to the agent that asked for its task after the end of its program" starts "[$(start 120 121 "$other" "$other")]"
    expect restart "" starts "[$(start 120 121 "$other" "$other"),$(start 140 141 'do T')]"
  done
  expect restart "UNKNOWN nobody saw an answer to the agent that asked for its task after the end of its program" starts "[$(start 120 null '' | jq -c '.text = null')]"
  again() {
    jq -cn --argjson starts "$1" '$starts' >"$work/run/starts.json"
    asked_again "$work/run"
  }
  cp "$work/restart"/*.json "$work/run"
  same "the task in the first turn" "$(again "[$(start 20 21 'do T'),$(start 120 121 'do T')]")" '   starts of a task after the end of the agent program: 1, and the task came in turn 1'
  same "the task in the second turn" "$(again "[$(start 120 121 "$refused" "$refused"),$(start 140 141 'do T')]")" '   starts of a task after the end of the agent program: 2, and the task came in turn 2'
  same "no task after the end" "$(again "[$(start 20 21 'do T')]")" '   starts of a task after the end of the agent program: 0, and the task came in no turn'
}

judge_start_again() {
  local again
  task_starts <"$dir/last.json" >"$dir/starts.json"
  asked_again "$dir"
  again=$(judge_restart "$dir") || unknown "the observations cannot be read"
  wrong=$(judged_both "$wrong" "$again")
}
