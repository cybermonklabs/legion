# shellcheck shell=bash
# shellcheck disable=SC2154
judge_child() {
  local file files=()
  for file in kill beats seen work published; do files+=(--slurpfile "$file" "$1/$file.json"); done
  jq -rn "${files[@]}" '
    def time: (capture("^(?<whole>[0-9T:-]+)(?<part>[.][0-9]+)?Z$") // error("not a time: \(.)")) | (.whole + "Z" | fromdateiso8601) + ("0" + (.part // "") | tonumber);
    $kill[0] as $kill |
    [$beats[0][] | select(.last != null)] as $ran |
    (first($ran[] | select(.name | endswith("/live-child.agent"))) // null) as $child |
    ([$ran[].last] | max) as $end |
    [$work[0].attempts[] | select(.definition.role == "implementer")] as $attempts |
    [$attempts[] | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number} | select(IN($kill.known[]) | not)] as $again |
    [$published[0][] | select(.payload.kind? == "task-waiting" and ({attempt: .payload.attempt, launch: .payload.launch} | IN($again[])))] as $told |
    ([$told[0].at, $seen[0]] | map(values) | min) as $launched |
    ($again[0] as $new | first($attempts[] | select(.id == $new.attempt) | .launches[] | select(.number == $new.launch - 1) | .ended_at | values | time) // null) as $ended |
    if $child == null then "UNKNOWN nobody saw the child of the agent"
    elif $child.pid != $child.group then "UNKNOWN the child is still in a process group of its agent"
    elif $child.last <= $kill.at then "UNKNOWN the child did not outlive the agent program"
    elif $again == [] then "the work got no launch after the end of the agent program"
    elif $launched != null and $launched < $end then "the second agent got its launch, and a child of the first one still ran \($end - $launched | ceil) seconds later"
    elif $told == [] then "UNKNOWN nobody saw the message about the second launch"
    elif ($again | length) > 1 then "the work got \($again | length) launches after the end of the child"
    elif $attempts[-1].report == null then "the task has no report"
    elif $ended == null then "UNKNOWN Dispatch does not say when the launch before the second one ended"
    elif $ended < $end then "UNKNOWN the launch before the second one ended \($end - $ended | . * 100 | round / 100) seconds before the last line of the child, so nobody saw that the second one came after that line"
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

test_child() {
  ran() { printf '{"name":"%s","pid":"%s","group":"70","first":10,"last":%s}' "$1" "$2" "$3"; }
  sent_again() { sent_at "$1" a | jq -c '.payload.launch = 2'; }
  ended() { jq -c --arg at "1970-01-01T00:01:$1Z" '.launches[0].ended_at = $at'; }
  one=child
  files kill '{"at":100,"known":[{"attempt":"a","launch":1}]}' beats "[$(ran one/live-child.agent 70 100.4)]" seen 132 work "$(work_with "$(task a r1 2 | ended 40.500001)")" published "[$(sent_at 0 a),$(sent_again 130),$(sent_again 131)]"
  expect child ""
  expect child "UNKNOWN nobody saw the child of the agent" beats '[]'
  expect child "UNKNOWN nobody saw the child of the agent" beats '[{"name":"one/live-child.agent","pid":"70","group":"70","first":null,"last":null}]'
  expect child "UNKNOWN nobody saw the child of the agent" beats "[$(ran /tmp/live-child.X-1 70 300)]"
  expect child "UNKNOWN the child is still in a process group of its agent" beats "[$(ran one/live-child.agent 71 100.4)]"
  expect child "UNKNOWN the child did not outlive the agent program" beats "[$(ran one/live-child.agent 70 100)]"
  expect child "the work got no launch after the end of the agent program" work "$(work_with "$(task a r1)")"
  expect child "UNKNOWN nobody saw the message about the second launch" published "[$(sent_at 0 a)]"
  expect child "the second agent got its launch, and a child of the first one still ran 21 seconds later" beats "[$(ran one/live-child.agent 70 150.5)]"
  expect child "the second agent got its launch, and a child of the first one still ran 21 seconds later" beats "[$(ran one/live-child.agent 70 100.4),$(ran /tmp/live-child.X-1 70 150.5)]"
  expect child "the second agent got its launch, and a child of the first one still ran 2 seconds later" seen 99 beats "[$(ran one/live-child.agent 70 100.4)]"
  expect child "the second agent got its launch, and a child of the first one still ran 2 seconds later" seen 99 published "[$(sent_at 0 a)]"
  expect child "" seen null
  expect child "the work got 2 launches after the end of the child" work "$(work_with "$(task a r1 3)")"
  expect child "the task has no report" work "$(work_with "$(task a '' 2)")"
  expect child "UNKNOWN Dispatch does not say when the launch before the second one ended" work "$(work_with "$(task a r1 2)")"
  expect child "UNKNOWN Dispatch does not say when the launch before the second one ended" work "$(work_with "$(task a '' | ended 42)" "$(task b r2)")" published "[$(sent_at 0 a),$(sent_at 130 b)]"
  expect child "UNKNOWN the launch before the second one ended 1.5 seconds before the last line of the child, so nobody saw that the second one came after that line" \
    beats "[$(ran one/live-child.agent 70 102.1)]" work "$(work_with "$(task a r1 2 | ended 40.6)")" seen 102.3 published "[$(sent_at 0 a),$(sent_again 112)]"
  expect child "" beats "[$(ran one/live-child.agent 70 102)]" work "$(work_with "$(task a r1 2 | ended 42)")"
  same "the beats of two writers" "$(printf 'one/live-child.agent\t70 70\t1.5\t2.5\n/tmp/live-child.X-1\t8 9\t\t8 9\n' | beats_in)" \
    '[{"name":"one/live-child.agent","pid":"70","group":"70","first":1.5,"last":2.5},{"name":"/tmp/live-child.X-1","pid":"8","group":"9","first":null,"last":null}]'
  same "the control, and its launch came too early" "$(judged_unseen 'the second agent got its launch, and a child of the first one still ran 9 seconds later')" ''
  same "the control, and nothing was wrong" "$(judged_unseen '')" 'UNKNOWN a process that the launcher cannot see ran on, and the judge did not say that the launch came too early: it found nothing wrong'
  same "the control, and nobody saw it" "$(judged_unseen 'UNKNOWN x')" 'UNKNOWN x'
}

in_pod() {
  local reach=()
  cluster_of "${AGENT_STAGING_CONTEXT:-}"
  kubectl "${reach[@]}" --namespace "$AGENT_STAGING_NAMESPACE" exec "$pod" --container roles -- "$@"
}
# shellcheck disable=SC2016
beats() {
  in_pod sh -c 'cd /legion/scratch/state && for file in */live-child.agent /tmp/live-child.*; do
      [ ! -e "$file" ] || printf "%s\t%s\t%s\t%s\n" "$file" "$(sed -n 1p "$file")" "$(sed -n 2p "$file")" "$(tail -n 1 "$file")"; done' |
    beats_in >"$dir/beats-now.json" && mv "$dir/beats-now.json" "$dir/beats.json"
}
writes() { beats && jq -e --arg name "$1" 'any(.[]; (.name | endswith($name)) and .last != null)' "$dir/beats.json" >/dev/null; }
launched_again() {
  works_now || return 1
  if jq -e --slurpfile kill "$dir/kill.json" 'any(.attempts[]; .definition.role == "implementer" and (.id as $attempt | any(.launches[]; {attempt: $attempt, launch: .number} | IN($kill[0].known[]) | not)))' "$dir/work.json" >/dev/null &&
    [ "$(cat "$dir/seen.json")" = null ]; then date +%s.%N >"$dir/seen.json"; fi
  keep published published && beats && wrong=$(judge_child "$dir") && [[ $wrong != *"no launch after"* && $wrong != *"about the second launch" ]]
}

# shellcheck disable=SC2016
kill_program() {
  local top
  top=$(staging read "$issue" agents | jq -er --arg agents "$agents" 'first(.[] | select(.agent | IN($agents / " " | .[]))) | .pids[0]') || return 1
  in_pod sh -c 'program=$1
    if tr "\0" " " <"/proc/$1/cmdline" | grep -q " role-init "; then
      program=$(sed -s -n "s/^\([0-9]*\) (.*) [A-Z] $1 \([-0-9]* \)\{17\}\([0-9]*\) .*/\3 \1/p" /proc/[0-9]*/stat 2>/dev/null | sort -n | sed -n "1s/.* //p"); fi
    [ -n "$program" ] && kill -KILL "$program" || exit 1
    while grep -q ") [^ZX] " "/proc/$program/stat" 2>/dev/null; do sleep 0.05; done
    date +%s.%N' sh "$top"
}
end_stray() { [ -z "$stray" ] || in_pod kill -KILL "$stray" || true; stray=''; }
end_child() {
  trap '' INT TERM HUP
  trap - EXIT
  end_stray
  end_run "$1"
}

run_child() {
  local at
  stray=''
  trap 'end_child $?' EXIT
  trap 'end_child 129' HUP
  trap 'end_child 130' INT
  trap 'end_child 143' TERM
  at_work
  pod=$(staging read "$issue" pod | jq -er .name) || unknown "nobody can read the pod"
  within 900 "the child of the implementer runs" writes /live-child.agent || unknown "the implementer started no child"
  within 900 "the implementer runs a long command" sleeping || unknown "the implementer runs no command of 100 seconds"
  if [ "$case" = live-child-unseen ]; then
    # shellcheck disable=SC2016
    stray=$(in_pod sh -c '{ echo beside agents; n=0; while [ $n -lt 9000 ]; do date +%s.%N; sleep 0.2; n=$((n+1)); done; } </dev/null >"$1" 2>/dev/null & echo $!' sh "/tmp/live-child.$issue") && [ -n "$stray" ] || unknown "the process beside the agents did not start"
    within 60 "a process that the launcher cannot see runs" writes "/live-child.$issue" || unknown "the process beside the agents writes nothing"
  fi
  works_now || unknown "nobody can read the launch before the kill"
  at=$(kill_program) || unknown "the agent program was not ended"
  echo null >"$dir/seen.json"
  jq --argjson at "$at" '{$at, known: [.attempts[] | select(.definition.role == "implementer") | .id as $attempt | .launches[] | {attempt: $attempt, launch: .number}]}' "$dir/work.json" >"$dir/kill.json"
  within 1800 "the same work has another launch" launched_again || true
  [ "$case" = live-child-unseen ] || within 3600 "the task has a report" reported 1 || true
  sleep 10
  { works_now && keep published published && beats && keep conversation last; } || unknown "nobody can read what happened"
  end_stray
  wrong=$(judge_child "$dir") || unknown "the observations cannot be read"
  jq -r --slurpfile kill "$dir/kill.json" '.[] | select((.name | endswith("/live-child.agent")) and .last != null) | "   the child of the agent wrote for \(.last - $kill[0].at | . * 10 | floor / 10) seconds after the kill"' "$dir/beats.json"
  if [ "$case" = live-child-unseen ]; then
    printf '   the judge said: %s\n' "${wrong:-nothing}"
    wrong=$(judged_unseen "$wrong")
  else
    judge_start_again
  fi
  end_case "$program $case" "$wrong"
}
