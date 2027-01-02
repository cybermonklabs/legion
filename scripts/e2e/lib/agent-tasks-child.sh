# shellcheck shell=bash
# shellcheck disable=SC2154
judge_child() {
  local file files=()
  for file in kill beats work published; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    $kill[0] as $kill |
    [$beats[0][] | select(.last != null)] as $seen |
    (first($seen[] | select(.name | endswith("/live-child.agent"))) // null) as $child |
    ([$seen[].last] | max) as $end |
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [$attempts[] | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number} | select(IN($kill.known[]) | not)] as $again |
    [$published[0][] | select(.payload.kind? == "task-waiting" and ({attempt: .payload.attempt, launch: .payload.launch} | IN($again[])))] as $told |
    if $child == null then "UNKNOWN nobody saw the child of the agent"
    elif $child.pid != $child.group then "UNKNOWN the child is still in a process group of its agent"
    elif $child.last < $kill.at then "UNKNOWN the child had ended before the agent program"
    elif $again == [] then "the work got no launch after the end of the agent program"
    elif $told == [] then "UNKNOWN nobody saw the message about the second launch"
    elif $told[0].at < $end then "the second agent got its launch, and a child of the first one still ran \($end - $told[0].at | floor) seconds later"
    elif ($again | length) > 1 then "the work got \($again | length) launches after the end of the child"
    elif $attempts[-1].report == null then "the task has no report"
    else "" end'
}

judged_unseen() {
  case $1 in
    'the second agent got its launch, and a child of the first one still ran '*) ;;
    UNKNOWN*) printf '%s' "$1" ;;
    *) printf 'UNKNOWN a process that the launcher cannot see ran on, and the judge did not say that the launch came too early: %s' "${1:-it found nothing wrong}" ;;
  esac
}

beats_in() {
  jq -cRn '[inputs | split("\t") | {name: .[0], pid: (.[1] | split(" ")[0]), group: (.[1] | split(" ")[1]), first: (.[2] | tonumber? // null), last: (.[3] | tonumber? // null)}
    | if .first == null then .last = null else . end]'
}

said_child() { judge_child "$1"; }
test_child() {
  ran() { printf '{"name":"%s","pid":"%s","group":"70","first":10,"last":%s}' "$1" "$2" "$3"; }
  sent_again() { sent_at "$1" a | jq -c '.payload.launch = 2'; }
  one=child
  files kill '{"at":100,"known":[{"attempt":"a","launch":1}]}' beats "[$(ran one/live-child.agent 70 100.4)]" work "$(work_with "$(task a r1 2)")" published "[$(sent_at 0 a),$(sent_again 130),$(sent_again 131)]"
  expect child ""
  expect child "UNKNOWN nobody saw the child of the agent" beats '[]'
  expect child "UNKNOWN nobody saw the child of the agent" beats '[{"name":"one/live-child.agent","pid":"70","group":"70","first":null,"last":null}]'
  expect child "UNKNOWN nobody saw the child of the agent" beats "[$(ran /tmp/live-child.X-1 70 300)]"
  expect child "UNKNOWN the child is still in a process group of its agent" beats "[$(ran one/live-child.agent 71 100.4)]"
  expect child "UNKNOWN the child had ended before the agent program" beats "[$(ran one/live-child.agent 70 99)]"
  expect child "the work got no launch after the end of the agent program" work "$(work_with "$(task a r1)")"
  expect child "UNKNOWN nobody saw the message about the second launch" published "[$(sent_at 0 a)]"
  expect child "the second agent got its launch, and a child of the first one still ran 20 seconds later" beats "[$(ran one/live-child.agent 70 150.5)]"
  expect child "the second agent got its launch, and a child of the first one still ran 20 seconds later" beats "[$(ran one/live-child.agent 70 100.4),$(ran /tmp/live-child.X-1 70 150.5)]"
  expect child "the work got 2 launches after the end of the child" work "$(work_with "$(task a r1 3)")"
  expect child "the task has no report" work "$(work_with "$(task a '' 2)")"
  expect child "" work "$(work_with "$(task a '')" "$(task b r2)")" published "[$(sent_at 0 a),$(sent_at 130 b)]"
  same "the beats of two writers" "$(printf 'one/live-child.agent\t70 70\t1.5\t2.5\n/tmp/live-child.X-1\t8 9\t\t8 9\n' | beats_in)" \
    '[{"name":"one/live-child.agent","pid":"70","group":"70","first":1.5,"last":2.5},{"name":"/tmp/live-child.X-1","pid":"8","group":"9","first":null,"last":null}]'
  same "the control, and its launch came too early" "$(judged_unseen 'the second agent got its launch, and a child of the first one still ran 9 seconds later')" ''
  same "the control, and nothing was wrong" "$(judged_unseen '')" 'UNKNOWN a process that the launcher cannot see ran on, and the judge did not say that the launch came too early: it found nothing wrong'
  same "the control, and nobody saw it" "$(judged_unseen 'UNKNOWN x')" 'UNKNOWN x'
}

in_pod() {
  local cluster=(--kubeconfig /dev/null)
  [ -z "${AGENT_STAGING_CONTEXT:-}" ] || cluster=(--context "$AGENT_STAGING_CONTEXT")
  kubectl "${cluster[@]}" --namespace "$AGENT_STAGING_NAMESPACE" exec "$pod" --container roles -- sh -c "$1" sh "${@:2}"
}
# shellcheck disable=SC2016
beats() {
  in_pod 'cd /legion/scratch/state && for file in */live-child.agent /tmp/live-child.*; do
      [ ! -e "$file" ] || printf "%s\t%s\t%s\t%s\n" "$file" "$(sed -n 1p "$file")" "$(sed -n 2p "$file")" "$(tail -n 1 "$file")"; done' |
    beats_in >"$dir/beats-now.json" && mv "$dir/beats-now.json" "$dir/beats.json"
}
writes() { beats && jq -e --arg name "$1" 'any(.[]; (.name | endswith($name)) and .last != null)' "$dir/beats.json" >/dev/null; }
launched_again() {
  works_now && keep published published && beats && wrong=$(judge_child "$dir") && [[ $wrong != *"no launch after"* && $wrong != *"about the second launch" ]]
}

run_child() {
  local stray='' at
  # shellcheck disable=SC2016
  local beat='echo "$$ $(cut -d" " -f5 /proc/$$/stat)"; n=0; while [ $n -lt 3600 ]; do date +%s.%N; sleep 0.5; n=$((n+1)); done'
  at_work
  pod=$(staging read "$issue" pod | jq -er .name) || unknown "nobody can read the pod"
  within 900 "the child of the implementer runs" writes /live-child.agent || unknown "the implementer started no child"
  within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
  if [ "$case" = live-child-unseen ]; then
    # shellcheck disable=SC2016
    stray=$(in_pod 'setsid sh -c "$1" </dev/null >"$2" 2>/dev/null & echo $!' "$beat" "/tmp/live-child.$issue") && [ -n "$stray" ] || unknown "the process beside the agents did not start"
    within 60 "a process that the launcher cannot see runs" writes "/live-child.$issue" || unknown "the process beside the agents writes nothing"
  fi
  { works_now && at=$(in_pod 'date +%s.%N'); } || unknown "nobody can read the launch before the kill"
  jq --argjson at "$at" '{$at, known: [.attempts[] | select(.definition.role == "implementer") | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number}]}' "$dir/work.json" >"$dir/kill.json"
  staging "do" "$issue" kill agent >/dev/null || unknown "the agent was not ended"
  within 1800 "the same work has another launch" launched_again || true
  [ "$case" = live-child-unseen ] || within 3600 "the task has a report" reported 1 || true
  sleep 10
  { works_now && keep published published && beats; } || unknown "nobody can read what happened"
  # shellcheck disable=SC2016
  [ -z "$stray" ] || in_pod 'kill "$1"' "$stray" || true
  wrong=$(judge_child "$dir") || unknown "the observations cannot be read"
  if [ "$case" = live-child-unseen ]; then
    printf '   the judge said: %s\n' "${wrong:-nothing}"
    wrong=$(judged_unseen "$wrong")
  fi
  end_case "$program $case" "$wrong"
}
