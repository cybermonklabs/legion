#!/usr/bin/env bash
# One case of "the architect of an issue acts in Dispatch with its own login" on a copy of the whole system.
#
#   agent-architect.sh --program omp --case CASE --run-dir DIR
#   agent-architect.sh --self-test
#
# PROGRAM is the program of the architect: omp, claude-code or codex. agent-system.ts starts the copy, with the settings
# of scripts/e2e/agent-architect-texts/PROGRAM.yaml, and runs this command on it.
#
# acts: the architect registers two plans, closes an issue and takes a task of another issue, with `dispatch plan
# register`, `dispatch issue close` and `dispatch task take`.
# refused: a worker of the issue, the architect of another tree and an architect that was replaced run the same three
# commands. Each command exits 1, and nothing changes in Dispatch.
#
# The judges read the conversations, the records of Dispatch and Dispatch's log of its requests. staging-run.ts makes,
# starts, saves and cleans up the issues, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"
texts="$root/scripts/e2e/agent-architect-texts"

# shellcheck disable=SC2016
records='
  def calls: [.[] | select(.kind == "result")] as $results | .[] | select(.kind == "call") | . as $call
    | {command: (.text // "" | (fromjson? // {}) | if type == "object" then .command? // "" else "" end | tostring),
       said: (first($results[] | select(.id == $call.id) | .text | strings) // "")};
  def told($act; $issue; $done):
    [$talk[0] | calls | select((.command | test("\\bdispatch " + $act + "\\b(?!.*(--help|--dry-run))")) and (.command | contains($issue)))] as $tries |
    if $tries == [] then "UNKNOWN the architect did not run dispatch \($act) for \($issue)"
    else ([$tries[].said | split("\n")[] | select(startswith("dispatch \($act): "))] | last // "no line of the command" | .[:400]) as $line |
      "dispatch \($act) for \($issue) did not say that it is \($done). It said: \($line)" end;
  def good: .status < 300;
  def of_daemon: .caller | startswith("legion-daemon:");
  def request($method; $path; $session): first($requests[0][] | select(good and .method == $method and .path == $path and .caller == $session)) // null;
  def direct($request; $did):
    if $request == null then "the log of Dispatch has no request of the session of the architect that \($did)"
    elif any($requests[0][]; good and of_daemon) | not then "UNKNOWN the log of Dispatch has no request of the daemon at all, so it cannot show that one is missing"
    else "" end;
  def daemon_was_first($request): any($requests[0][]; good and of_daemon and .method == $request.method and .path == $request.path and .time <= $request.time);
'

# judge DIR JQ-ARGUMENT...: each file of DIR is a variable with its name.
judge() {
  local file files=()
  for file in "$1"/*.json; do files+=(--slurpfile "$(basename "$file" .json)" "$file"); done
  jq -rn "${files[@]}" "${@:2}"
}

# judge_register DIR ISSUE SESSION STARTS: STARTS is yes where the daemon must start a task of the plan.
# shellcheck disable=SC2016
judge_register() {
  judge "$1" --arg issue "$2" --arg session "$3" --arg starts "$4" "$records"'
    ([$talk[0] | calls.said | capture("Version (?<n>\\d+) of the plan of \($issue) is registered").n | tonumber] | last) as $version |
    (first($events[0][] | select(.type == "plan.recorded" and .payload.source == "owner" and .payload.version == $version)) // null) as $event |
    if $version == null then told("plan register"; $issue; "registered")
    elif $event == null then "Dispatch has no event of version \($version) of the plan of \($issue)"
    elif $event.actor.kind != "session" or $event.actor.id != $session then "the plan of \($issue) is from \($event.actor.kind) \($event.actor.id), not from the session of the architect"
    elif $work[0].plan.source != "owner" or $work[0].plan.id != $event.payload.id or $work[0].plan.version != $version then "Dispatch did not select version \($version) of the plan of \($issue)"
    else direct(request("PUT"; "/api/v2/issues/\($issue)/plans/\($event.payload.id)"; $session); "registered the plan") as $wrong |
      if $wrong != "" then $wrong
      elif $starts == "yes" and (any($work[0].attempts[]; .plan_id == $event.payload.id and .plan_version == $version and .launches != []) | not) then "the daemon did not start a task of the plan"
      else "" end
    end'
}

# judge_take DIR ISSUE SOURCE SESSION: the architect of ISSUE took a task of SOURCE.
# shellcheck disable=SC2016
judge_take() {
  judge "$1" --arg issue "$2" --arg source "$3" --arg session "$4" "$records"'
    ([$talk[0] | calls.said | capture("Your team has the task \\S+ of \($source) now, in attempt (?<id>[0-9a-f-]{36})").id] | last) as $taken |
    (first($work[0].attempts[] | select(.id == $taken)) // null) as $attempt |
    [$launches[0][] | select(.attempt == $taken)] as $started |
    request("POST"; "/api/v2/issues/\($source)/tasks/{task}/take"; $session) as $request |
    if $taken == null then told("task take"; $source; "taken")
    elif $attempt == null then "Dispatch has no attempt \($taken) on \($source)"
    elif $attempt.team_issue != $issue then "the attempt belongs to the team of \($attempt.team_issue // $source), not to that of \($issue)"
    elif any($team[0].attempts[]; .team_run == $attempt.team_run) | not then "the attempt is of the run \($attempt.team_run), and \($issue) has no attempt of that run"
    elif any($events[0][]; .type == "workflow.task.changed" and .actor.kind == "session" and .actor.id == $session) | not then "\($source) has no event of the take from the session of the architect"
    else direct($request; "took the task") as $wrong |
      if $wrong != "" then $wrong
      elif daemon_was_first($request) then "the daemon took the task before the architect did"
      elif $attempt.launches == [] or $started == [] then "the daemon did not launch the task"
      elif ($attempt.launches | length) > 1 or ($started | length) > 1 then "the task was launched \([$attempt.launches, $started | length] | max) times"
      elif $attempt.report == null then "the task has no report on \($source)"
      elif any($team[0].attempts[]; .id == $taken) then "the attempt is on \($issue) too"
      else "" end
    end'
}

# judge_close DIR ISSUE SESSION MARK: MARK is in the reason that the architect gives.
# shellcheck disable=SC2016
judge_close() {
  judge "$1" --arg issue "$2" --arg session "$3" --arg mark "$4" "$records"'
    (first($events[0][] | select(.type == "issue.closed")) // null) as $event |
    [$comments[0][] | select(.author == $session)] as $words |
    request("POST"; "/api/v2/issues/\($issue)/close"; $session) as $request |
    if any($talk[0] | calls; .said | contains("\($issue) is closed as verified.")) | not then told("issue close"; $issue; "closed as verified")
    elif $event == null then "Dispatch has no event of the close of \($issue)"
    elif $event.actor.kind != "session" or $event.actor.id != $session then "\($issue) was closed by \($event.actor.kind) \($event.actor.id), not by the session of the architect"
    elif $event.payload.close.disposition != "verified" then "the close is \($event.payload.close.disposition // "of no kind"), not verified"
    elif ($words | length) != 1 then "\($issue) has \($words | length) comments of the session of the architect, want its reason alone"
    elif $words[0].body | contains($mark) | not then "the comment of the architect is not its reason"
    else direct($request; "closed the issue") as $wrong |
      if $wrong != "" then $wrong
      elif daemon_was_first($request) then "the daemon closed the issue before the architect did"
      else "" end
    end'
}

# judge_refused DIR CALLER SESSION MARK PLANNED HELD CLOSED: what CALLER was told for the plan of PLANNED, for a task of
# HELD and for the close of CLOSED, with what Dispatch had before and after.
# shellcheck disable=SC2016
judge_refused() {
  judge "$1" --arg caller "$2" --arg session "$3" --arg mark "$4" --arg planned "$5" --arg held "$6" --arg closed "$7" '
    def act($word): $said[0] | split("\($word)-\($mark) ") |
      if length < 2 then null else {text: (.[0] | split("-\($mark) ") | last), exit: (.[1] | split("\n")[0])} end;
    def judged($word; $command; $path; $refusals):
      act($word) as $act |
      [$requests[0][] | select(.caller == $session and .method != "GET" and (.path | startswith("/api/v2/issues/" + $path))) | .status] as $statuses |
      if $act == null then "UNKNOWN the \($caller) did not run dispatch \($command)"
      elif $act.exit == "0" then "dispatch \($command) did not refuse the \($caller)"
      elif $act.exit != "1" then "dispatch \($command) of the \($caller) ended with \($act.exit), not with 1"
      elif $act.text | contains("dispatch \($command): ") | not then "dispatch \($command) gave the \($caller) no reason"
      elif $statuses == [] then "UNKNOWN Dispatch had no request of the \($caller) for dispatch \($command)"
      elif $statuses - $refusals != [] then "Dispatch answered the \($caller) \($statuses | map(tostring) | join(", ")) for dispatch \($command), want \($refusals | map(tostring) | join(" or "))"
      else "" end;
    judged("register"; "plan register"; "\($planned)/plans/"; [403]),
    judged("take"; "task take"; "\($held)/tasks/"; if $caller == "architect of another tree" then [403, 409] else [403] end),
    judged("close"; "issue close"; "\($closed)/close"; [403]),
    (if $before[0] == $after[0] then empty else "after the commands of the \($caller) Dispatch has \($after[0] | tojson), and before \($before[0] | tojson)" end)
    | select(. != "")'
}

# certain_first: the faults of standard input, and then what nobody knows.
certain_first() { awk '/^UNKNOWN/ { late = late $0 "\n"; next } NF { print } END { printf "%s", late }'; }

self_test() {
  local work faults=0 one
  work=$(mktemp -d)
  files() {
    mkdir "$work/$one"
    while [ $# -gt 0 ]; do printf '%s' "$2" >"$work/$one/$1.json"; shift 2; done
  }
  # expect JUDGE WANT [FILE JSON]...: with the files of the good run but for these, the judge says WANT.
  expect() {
    local judge=$1 want=$2 said
    shift 2
    rm -rf "$work/run"
    cp -r "$work/$one" "$work/run"
    while [ $# -gt 0 ]; do printf '%s' "$2" >"$work/run/$1.json"; shift 2; done
    case $judge in
      register) said=$(judge_register "$work/run" X-1 s yes) ;;
      take) said=$(judge_take "$work/run" X-1 X-2 s) ;;
      close) said=$(judge_close "$work/run" X-3 s mark-1) ;;
      refused) said=$(judge_refused "$work/run" worker w mark-1 X-2 X-1 X-3) ;;
      other-tree) said=$(judge_refused "$work/run" "architect of another tree" w mark-1 X-2 X-1 X-3) ;;
    esac || said="the judge failed"
    [ "$said" = "$want" ] || { printf 'FAIL self-test %s: want "%s", got "%s"\n' "$judge" "$want" "$said" >&2; faults=1; }
  }
  ran() { jq -cn --arg command "$1" --arg text "$2" '[{at: 1, id: "c", kind: "call", text: ({$command} | tojson)}, {at: 2, id: "c", kind: "result", $text}]'; }
  asked() { jq -cn --arg caller "$1" --arg method "$2" --arg path "/api/v2/issues/$3" --argjson status "$4" --arg time "$5" '{$caller, $method, $path, $status, $time}'; }
  with() { jq -c "$1" <<<"$2"; }
  local daemon talk events now requests id=01234567-0123-4123-8123-0123456789ab take='X-2/tasks/{task}/take'
  daemon=$(asked legion-daemon:X PUT X-9/plans/p9 200 1)
  local blind="UNKNOWN the log of Dispatch has no request of the daemon at all, so it cannot show that one is missing"

  one=register
  talk=$(ran 'dispatch plan register --issue X-1 --document plan.md --version 2' $'Version 2 of the plan of X-1 is registered.\n{}')
  events='[{"type":"plan.recorded","actor":{"kind":"session","id":"legion-daemon:X"},"payload":{"id":"p","source":"default","version":null}},
    {"type":"plan.recorded","actor":{"kind":"session","id":"s"},"payload":{"id":"p","source":"owner","version":2}}]'
  now='{"plan":{"id":"p","version":2,"source":"owner"},"attempts":[{"id":"a","plan_id":"p","plan_version":2,"launches":[{"number":1}]}]}'
  requests="[$daemon,$(asked legion-daemon:X PUT X-1/plans/p 200 2),$(asked s PUT X-1/plans/p 200 5)]"
  files talk "$talk" events "$events" work "$now" requests "$requests"
  expect register ""
  expect register "UNKNOWN the architect did not run dispatch plan register for X-1" talk '[]'
  expect register "UNKNOWN the architect did not run dispatch plan register for X-1" talk "$(ran 'dispatch plan register --issue X-1 --help' 'help')"
  expect register "dispatch plan register for X-1 did not say that it is registered. It said: dispatch plan register: no" talk "$(ran 'dispatch plan register --issue X-1' $'dispatch plan register: no\n')"
  expect register "Dispatch has no event of version 2 of the plan of X-1" events "$(with '.[:1]' "$events")"
  expect register "the plan of X-1 is from session legion-daemon:X, not from the session of the architect" events "$(with '.[1].actor.id = "legion-daemon:X"' "$events")"
  expect register "Dispatch did not select version 2 of the plan of X-1" work "$(with '.plan.version = 1' "$now")"
  expect register "the log of Dispatch has no request of the session of the architect that registered the plan" requests "$(with '.[2].status = 403' "$requests")"
  expect register "$blind" requests "$(with '.[2:]' "$requests")"
  expect register "the daemon did not start a task of the plan" work "$(with '.attempts[0].launches = []' "$now")"
  expect register "the daemon did not start a task of the plan" work "$(with '.attempts[0].plan_version = 1' "$now")"

  one=take
  talk=$(ran 'dispatch task take --issue X-2 --task work' "Your team has the task work of X-2 now, in attempt $id. The Legion daemon starts it.")
  events='[{"type":"workflow.task.changed","actor":{"kind":"session","id":"s"},"payload":{"task":"work"}}]'
  now='{"attempts":[{"id":"'$id'","team_issue":"X-1","team_run":"run","launches":[{"number":1}],"report":{"id":"r"}}]}'
  requests="[$daemon,$(asked s POST "$take" 200 5)]"
  files talk "$talk" events "$events" work "$now" requests "$requests" team '{"attempts":[{"id":"a","team_run":"run"}]}' launches '[{"attempt":"a"},{"attempt":"'$id'"}]'
  expect take ""
  expect take "UNKNOWN the architect did not run dispatch task take for X-2" talk '[]'
  expect take "dispatch task take for X-2 did not say that it is taken. It said: dispatch task take: X-1 has no active task team" talk "$(ran 'dispatch task take --issue X-2 --task work' $'dispatch task take: X-1 has no active task team\n\nCommand exited with code 1')"
  expect take "dispatch task take for X-2 did not say that it is taken. It said: dispatch task take: no" talk "$(jq -cs 'add' <<<"$(ran 'dispatch task take --issue X-2 --task work' 'dispatch task take: no')$(ran 'dispatch comment --issue X-1 --body "dispatch task take --issue X-2 said no"' 'Posted comment 1' | jq -c 'map(.id = "d")')")"
  expect take "Dispatch has no attempt $id on X-2" work '{"attempts":[]}'
  expect take "the attempt belongs to the team of X-2, not to that of X-1" work "$(with '.attempts[0].team_issue = null' "$now")"
  expect take "X-2 has no event of the take from the session of the architect" events "$(with '.[0].actor.id = "legion-daemon:X"' "$events")"
  expect take "the log of Dispatch has no request of the session of the architect that took the task" requests "[$daemon]"
  expect take "$blind" requests "$(with '.[1:]' "$requests")"
  expect take "the daemon took the task before the architect did" requests "[$(asked legion-daemon:X POST "$take" 200 4),$(asked s POST "$take" 200 5)]"
  expect take "" requests "[$(asked legion-daemon:X POST "$take" 200 6),$(asked s POST "$take" 200 5)]"
  expect take "the daemon did not launch the task" work "$(with '.attempts[0].launches = []' "$now")"
  expect take "the daemon did not launch the task" launches '[{"attempt":"a"}]'
  expect take "the task was launched 2 times" work "$(with '.attempts[0].launches += [{"number":2}]' "$now")"
  expect take "the task was launched 2 times" launches '[{"attempt":"'$id'"},{"attempt":"'$id'"}]'
  expect take "the task has no report on X-2" work "$(with '.attempts[0].report = null' "$now")"
  expect take "the attempt is on X-1 too" team '{"attempts":[{"id":"'$id'","team_run":"run"}]}'
  expect take "the attempt is of the run run, and X-1 has no attempt of that run" team '{"attempts":[{"id":"a","team_run":"other"}]}'

  one=close
  talk=$(ran 'dispatch issue close --issue X-3 --reason "mark-1: done"' 'X-3 is closed as verified. Your words are a comment on it.')
  events='[{"type":"issue.closed","actor":{"kind":"session","id":"s"},"payload":{"close":{"disposition":"verified"}}}]'
  requests="[$daemon,$(asked s POST X-3/close 200 5)]"
  files talk "$talk" events "$events" requests "$requests" comments '[{"author":"ada","body":"hello"},{"author":"s","body":"mark-1: done"}]'
  expect close ""
  expect close "UNKNOWN the architect did not run dispatch issue close for X-3" talk '[]'
  expect close "dispatch issue close for X-3 did not say that it is closed as verified. It said: dispatch issue close: X-3 stays open" talk "$(ran 'dispatch issue close --issue X-3 --reason a' 'dispatch issue close: X-3 stays open')"
  expect close "Dispatch has no event of the close of X-3" events '[]'
  expect close "X-3 was closed by session legion-daemon:X, not by the session of the architect" events "$(with '.[0].actor.id = "legion-daemon:X"' "$events")"
  expect close "the close is cancelled, not verified" events "$(with '.[0].payload.close.disposition = "cancelled"' "$events")"
  expect close "X-3 has 0 comments of the session of the architect, want its reason alone" comments '[{"author":"ada","body":"mark-1"}]'
  expect close "X-3 has 2 comments of the session of the architect, want its reason alone" comments '[{"author":"s","body":"mark-1"},{"author":"s","body":"mark-1"}]'
  expect close "the comment of the architect is not its reason" comments '[{"author":"s","body":"hello"}]'
  expect close "the log of Dispatch has no request of the session of the architect that closed the issue" requests "[$daemon]"
  expect close "$blind" requests "$(with '.[1:]' "$requests")"
  expect close "the daemon closed the issue before the architect did" requests "[$(asked legion-daemon:X POST X-3/close 200 4),$(asked s POST X-3/close 200 5)]"

  one=refused
  local said=$'dispatch plan register: no\nregister-mark-1 1\ndispatch task take: no\ntake-mark-1 1\ndispatch issue close: no\nclose-mark-1 1\n'
  text() { jq -cn --arg said "${said/"$1"/"$2"}" '$said'; }
  requests="[$(asked w PUT X-2/plans/p 403 1),$(asked w POST 'X-1/tasks/{task}/take' 403 2),$(asked w GET X-3/close 200 3),$(asked w POST X-3/close 403 3)]"
  files said "$(text '' '')" before '{"plan":null}' after '{"plan":null}' requests "$requests"
  expect refused ""
  expect other-tree ""
  expect other-tree "" requests "$(with '.[1].status = 409' "$requests")"
  expect refused "Dispatch answered the worker 409 for dispatch task take, want 403" requests "$(with '.[1].status = 409' "$requests")"
  expect refused "Dispatch answered the worker 400 for dispatch issue close, want 403" requests "$(with '.[3].status = 400' "$requests")"
  expect refused "Dispatch answered the worker 403, 200 for dispatch plan register, want 403" requests "$(with ". + [$(asked w PUT X-2/plans/p 200 4)]" "$requests")"
  expect refused "UNKNOWN Dispatch had no request of the worker for dispatch plan register" requests "$(with '.[0].caller = "x"' "$requests")"
  expect refused "dispatch plan register did not refuse the worker" said "$(text 'register-mark-1 1' 'register-mark-1 0')"
  expect refused "dispatch task take did not refuse the worker" said "$(text 'take-mark-1 1' 'take-mark-1 0')"
  expect refused "dispatch issue close of the worker ended with 2, not with 1" said "$(text 'close-mark-1 1' 'close-mark-1 2')"
  expect refused "dispatch task take gave the worker no reason" said "$(text 'dispatch task take: no' 'bash: dispatch: not found')"
  expect refused "UNKNOWN the worker did not run dispatch issue close" said "$(text 'close-mark-1 1' '')"
  expect refused 'after the commands of the worker Dispatch has {"plan":{"id":"p"}}, and before {"plan":null}' after '{"plan":{"id":"p"}}'
  [ "$(printf 'UNKNOWN a\nb\n\nUNKNOWN c\nd\n' | certain_first)" = $'b\nd\nUNKNOWN a\nUNKNOWN c' ] || { echo "FAIL self-test: a fault must come before what nobody knows" >&2; faults=1; }
  rm -rf "$work"
  [ "$faults" = 0 ] || exit 1
  echo "ok self-test"
}

program='' case='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
case $program in omp | claude-code | codex) ;; *) unknown "program '$program'" ;; esac
case $case in acts | refused) ;; *) unknown "case '$case'" ;; esac
[ -n "$dir" ] || unknown "--run-dir is needed"
[ -x "${AGENT_STAGING:-}" ] && [ -r "${AGENT_SYSTEM:-}" ] || unknown "the case needs a copy of the whole system"
self_test >/dev/null || unknown "the judges do not see their own faults"

system() { jq -er "$1" "$AGENT_SYSTEM"; }
in_cluster() { kubectl --namespace "$(system .kubernetes.namespace)" "$@" </dev/null; }
rows() { psql "$(system ".postgres.databases.$1")" -qAtX -v ON_ERROR_STOP=1 -c "select coalesce(json_agg(to_jsonb(r)), '[]') from ($2) r"; }
# keep FILE: saves JSON from standard input, and changes nothing when there is none.
keep() { jq -e . >"$dir/reading.json" && mv "$dir/reading.json" "$1"; }
# on PART COMMAND...: the helpers of agent-run.sh read and change the issue of this part of the run.
on() {
  local dir=$dir/$1
  shift
  "$@"
}
as_person() {
  curl -sS --max-time 60 --request "$1" --header "X-Dispatch-User: $(system .person)" --header 'Content-Type: application/json' "${@:3}" "$(system .dispatch.url)$2"
}
# events_of ISSUE: the row of a registered plan names its issue in its payload alone.
events_of() {
  rows dispatch "select seq, type, actor, payload, created_at from events where issue_key = '$1' or (type = 'plan.recorded' and payload->>'issue' = '$1') order by id"
}
comments_of() { rows dispatch "select author->>'id' as author, body from comments where issue_key = '$1' order by created_at"; }
requests_now() {
  jq -cR 'fromjson? | select(.message == "dispatch: request" and (.path | strings | test("^/api/v2/issues/[^/]+/(plans/|close$|tasks/[^/]+/take$)")))
    | {time, method, path, caller, status, user_agent}' "$(system .dispatch.log)" | jq -s .
}
architect_of() {
  rows dispatch "select session from issue_role_session_holders where issue_key = '$1' and role = 'architect' and daemon_proven order by recorded_at desc limit 1" |
    jq -er '.[0].session'
}
has_architect() { architect_of "$1" >/dev/null; }

# comes SECONDS WHAT COMMAND...: waits like within. Where it does not come, the log gets the end of the conversation of
# the architect.
comes() {
  ! within "$@" || return 0
  printf '   %s NOT within %s seconds: %s. The architect last:\n' "$(date -u +%FT%TZ)" "$1" "$2"
  staging read "$issue" conversation architect | jq -r '.[-6:][] | "   | \(.at) \(.kind) \(.name // ""): \(.text // "" | tostring | gsub("\n"; " ") | .[:400])"' || true
  return 1
}

others=()
end_case() {
  local status=$1 other
  trap '' INT TERM HUP
  trap - EXIT
  for other in "${others[@]}"; do
    [ -e "$dir/$other/manifest.json" ] || continue
    rmdir "$dir/$other/.lock" 2>/dev/null || true
    on "$other" runner cleanup --abort || printf 'cleanup of the issue in %s failed\n' "$dir/$other/manifest.json" >&2
  done
  end_run "$status"
}
# another PART ARGUMENT...: one more issue of this run. Its key is in $made.
another() {
  others=("$1" "${others[@]}")
  on "$1" runner create --case "agent-architect-$program-$case-$1" "${@:2}" || unknown "the issue '$1' was not made"
  made=$(jq -er .issue "$dir/$1/manifest.json") || unknown "the issue '$1' was not made"
  printf '   %s the issue "%s" is %s\n' "$(date -u +%FT%TZ)" "$1" "$made"
}

plan_registered() { events_of "$1" | jq -e 'any(.[]; .type == "plan.recorded" and .payload.source == "owner")' >/dev/null; }
# of_plan FILTER: an attempt of the registered plan of the issue for which FILTER is true.
# shellcheck disable=SC2120
of_plan() { staging read "$issue" work | jq -e '.plan as $plan | $plan.source == "owner" and any(.attempts[]; .plan_id == $plan.id and .plan_version == $plan.version and ('"$1"'))' >/dev/null; }
# tell TEXT: writes to the architect. The judges then read only what comes after it.
tell() {
  since=$(date +%s)
  staging "do" "$issue" say "$1" architect || unknown "nobody could write to the architect"
}
# planned_key: the key of the implementer's task in the plan of an issue, from its work on standard input.
planned_key() { jq -er '(first(.plan.tasks[] | select(.role == "implementer")).id) as $id | first(.tasks[] | select(.id == $id) | .key)'; }

# read_act ACT ISSUE: what the judge of each act reads.
read_act() {
  mkdir -p "$dir/$1"
  staging read "$issue" conversation architect | with_late_results | jq --argjson since "$since" 'map(select((.at // infinite) >= $since))' | keep "$dir/$1/talk.json" &&
    events_of "$2" | keep "$dir/$1/events.json" && requests_now | keep "$dir/$1/requests.json"
}
# settled ACT: the act holds, or the architect tried it and its turn ended.
settled() {
  [ -z "$wrong" ] || { [[ $wrong != UNKNOWN* && $wrong != "the daemon did not "* && $wrong != *" has no report on "* ]] && jq -e 'last.kind == "answer"' "$dir/$1/talk.json" >/dev/null; }
}
see_plan() {
  read_act plan "$issue" && staging read "$issue" work | keep "$dir/plan/work.json" && wrong=$(judge_register "$dir/plan" "$issue" "$session" yes) && settled plan
}
see_child_plan() {
  read_act child-plan "$other" && on other staging read "$other" work | keep "$dir/child-plan/work.json" &&
    wrong=$(judge_register "$dir/child-plan" "$other" "$session" no) && settled child-plan
}
see_close() {
  read_act close "$document" && comments_of "$document" | keep "$dir/close/comments.json" && wrong=$(judge_close "$dir/close" "$document" "$session" "$mark") && settled close
}
see_take() {
  read_act take "$other" && on other staging read "$other" work | keep "$dir/take/work.json" && staging read "$issue" work | keep "$dir/take/team.json" &&
    rows legion "select attempt, launch, team_run, task_key from task_agent_launches where issue = '$other'" | keep "$dir/take/launches.json" &&
    wrong=$(judge_take "$dir/take" "$issue" "$other" "$session") && settled take
}
# act NAME SECONDS WHAT COMMAND: waits for the act, prints its result with its records, and keeps its fault.
act() {
  wrong="UNKNOWN nobody could read the records"
  comes "$2" "$3" "$4" || true
  printf '   %s: %s\n' "$1" "${wrong:-holds}"
  [ ! -e "$dir/$1/requests.json" ] || jq -c --arg session "$session" '.[] | select(.caller == $session and .method != "GET")' "$dir/$1/requests.json" | tail -n 3
  [ ! -e "$dir/$1/events.json" ] || jq -c --arg session "$session" '.[] | select(.actor.id == $session and (.type | IN("plan.recorded", "workflow.task.changed", "issue.closed")))
    | {seq, type, actor: .actor.id, created_at, version: .payload.version, disposition: .payload.close.disposition}' "$dir/$1/events.json" | tail -n 3
  [ -z "$wrong" ] || case $wrong in UNKNOWN*) found+=("UNKNOWN $1: ${wrong#UNKNOWN }") ;; *) found+=("$1: $wrong") ;; esac
}

can_close() { as_person GET "/api/v2/issues/$document/close" >"$dir/close-state.json" && jq -e '.blockers == []' "$dir/close-state.json" >/dev/null; }
pass_check() {
  jq -cn --arg commit "$commit" '{check: "head", verdict: "pass", $commit, surface: "git", run: "git rev-parse main", observed: "it printed \($commit)",
    negative_control: "git rev-parse of a branch that does not exist prints no commit"}' |
    as_person POST "/api/v2/issues/$document/results" --data-binary @- >"$dir/result.json" && jq -e 'has("error") or has("code") | not' "$dir/result.json" >/dev/null
}
# make_other: an issue with a plan that nobody registered.
make_other() {
  another other --spec-file "$texts/taken.md" --plan-file "$texts/taken.plan.md" --parent "$issue"
  other=$made
}
approve_check() {
  as_person POST "/api/v2/artifacts/$(jq -r .result.check_artifact_id "$dir/result.json")/reviews" --data '{"state": "approved"}' >"$dir/review.json" &&
    jq -e '.state == "approved"' "$dir/review.json" >/dev/null
}
# make_document: an issue that a verified close takes. Its document is its work, and its check has a pass and is approved.
# Where Dispatch does not take the close, $wrong has the reason.
make_document() {
  local commit
  another document --spec-file "$texts/document.md" --verification-file "$texts/document.verification.md" --parent "$issue"
  document=$made
  commit=$(git --git-dir "$(system .github.repository)" rev-parse main) || unknown "nobody can read the default branch"
  within 120 "the check of $document has a pass" pass_check || { wrong="the check of $document has no pass: $(tr '\n' ' ' <"$dir/result.json" | cut -c1-600)"; return 1; }
  within 120 "the check of $document is approved" approve_check || { wrong="the check of $document is not approved: $(tr '\n' ' ' <"$dir/review.json" | cut -c1-600)"; return 1; }
  within 180 "nothing holds the close of $document" can_close || { wrong="the close of $document is held: $(tr '\n' ' ' <"$dir/close-state.json" | cut -c1-600)"; return 1; }
}

runs_program() { staging read "$issue" agents | jq -e --arg program "$program" 'any(.[]; .role == "architect" and .program == $program)' >/dev/null; }

run_acts() {
  local session key
  comes 2400 "the architect registered the plan of $issue" plan_registered "$issue" || unknown "the architect of $issue registered no plan"
  session=$(architect_of "$issue") || unknown "$issue has no architect"
  act plan 1200 "the daemon started a task of that plan" see_plan
  comes 1800 "the task of $issue has a report" of_plan '.report != null' || true

  make_other
  session=$(architect_of "$issue") || unknown "$issue has no architect"
  tell "The issue $other under yours has its plan in its document plan.md, and Dispatch has no registered plan of it. Register version 1 of that document as it stands, with the command dispatch plan register. Change nothing in the document, give $other no label and leave its status as it is. Then end your turn."
  act child-plan 1200 "the architect registered the plan of $other" see_child_plan

  session=$(architect_of "$issue") || unknown "$issue has no architect"
  tell "The task work of $other is ready, and your team does it. Take it with the command dispatch task take, and run that command once. Leave the status and the labels of $other as they are. If the command refuses, repeat what it said. Then end your turn."
  act take 2400 "the architect took the task of $other" see_take
  if [[ $wrong == *RUN_REPORT_NOT_FOUND* ]]; then
    mv "$dir/take" "$dir/take-by-slug"
    key=$(on other staging read "$other" work | planned_key) || unknown "nobody can read the task of $other"
    tell "Dispatch does not know the task work of $other by that name. Its key is $key. Take it with the command dispatch task take and that key, and run that command once. If the command refuses, repeat what it said. Then end your turn."
    act take 2400 "the architect took the task of $other by its key" see_take
  fi

  if make_document; then
    session=$(architect_of "$issue") || unknown "$issue has no architect"
    tell "The issue $document under yours is delivered: it is a document alone, and its check passed on the default branch. Close it with the command dispatch issue close. Give it this reason and no other word: $mark: the check passed on the default branch. Then end your turn."
    act close 1200 "the architect closed $document" see_close
  else
    printf '   close: UNKNOWN %s\n' "$wrong"
    found+=("UNKNOWN close: $wrong")
  fi

  printf '   tools of the plugins for these acts that the architect called: %s\n' \
    "$(staging read "$issue" conversation architect | jq -c '[.[] | select(.kind == "call" and (.name // "" | test("(register_plan|take_task|close_issue)$"))) | .name]')"
}

# A message that is sent before the first call of a new agent can find no session of it.
called_tool() { staging read "$issue" conversation "$1" | jq -e 'any(.[]; .kind == "call")' >/dev/null; }
commands_of() {
  printf 'dispatch plan register --issue %s --document plan.md --version 1; echo "register-%s $?"; ' "$other" "$1"
  printf 'dispatch task take --issue %s --task "%s"; echo "take-%s $?"; ' "$issue" "$line" "$1"
  printf 'dispatch issue close --issue %s --reason "%s"; echo "close-%s $?"' "$document" "$mark" "$1"
}
# state_now FILE: what the three commands would change.
state_now() {
  on other staging read "$other" work | keep "$dir/state-other.json" && staging read "$issue" work | keep "$dir/state-issue.json" &&
    events_of "$document" | keep "$dir/state-document.json" && comments_of "$document" | keep "$dir/state-comments.json" &&
    jq -n --slurpfile other "$dir/state-other.json" --slurpfile issue "$dir/state-issue.json" --slurpfile document "$dir/state-document.json" \
      --slurpfile comments "$dir/state-comments.json" --arg line "$line" '{plan: $other[0].plan, taken: $other[0].attempts, line: [$issue[0].attempts[] | select(.task_key == $line) | {id, team_issue}],
        closed: [$document[0][] | select(.type == "issue.closed")], comments: $comments[0]}' | keep "$1"
}
# refuses CALLER NAME SESSION COMMAND...: COMMAND has the caller run the three commands, and saves what they said.
refuses() {
  local caller=$1 at=$dir/$2 told=$mark-$2 session=$3 said
  shift 3
  mkdir -p "$at"
  state_now "$at/before.json" || unknown "nobody can read what Dispatch has"
  if "$@"; then
    sleep 5
    { state_now "$at/after.json" && requests_now | keep "$at/requests.json"; } || unknown "nobody can read what Dispatch has"
    said=$(judge_refused "$at" "$caller" "$session" "$told" "$other" "$issue" "$document") || unknown "the records cannot be read"
    jq -r 'split("\n")[] | select(test("^dispatch |^[a-z]+-mark-")) | "   | \(.[:300])"' "$at/said.json"
    jq -c --arg session "$session" '.[] | select(.caller == $session and .method != "GET") | {time, method, path, caller, status}' "$at/requests.json" | tail -n 3
  else
    said="UNKNOWN the $caller did not run the commands"
  fi
  printf '   %s: %s\n' "$caller" "${said:-refused}"
  [ -z "$said" ] || found+=("$said")
}
told_role() {
  on "$1" staging read "$2" conversation "$3" | with_late_results | jq -e --arg end "close-$told " '[.[] | select(.kind == "result") | .text | strings | select(contains($end))] | last | values' |
    keep "$at/said.json"
}
# by_message PART ISSUE ROLE: PART is the directory of the issue, and "." for the first issue of the run.
by_message() {
  on "$1" staging "do" "$2" say "This checks that Dispatch refuses a caller that may not do an act. Run this one shell command once, exactly as it stands, and do nothing else for it. Each of its three parts must be refused, and that is right. Then go on with your own work, or end your turn when you have none.

    $(commands_of "$told")" "$3" || return 1
  comes 1200 "the $3 of $2 ran the commands" told_role "$@"
}

# In the pod: takes the login of a process of the session $1, waits for the file $2, and then runs the command $3 with it.
# shellcheck disable=SC2016
with_login='
  for try in $(seq 1 300); do
    for each in /proc/[0-9]*; do
      login=()
      while IFS= read -r -d "" setting; do login+=("$setting"); done 2>/dev/null <"$each/environ" || continue
      case " ${login[*]} " in *" DISPATCH_SESSION_ID=$1 "*) ;; *) continue ;; esac
      echo "has the login"
      until [ -e "$2" ]; do sleep 1; done
      exec env -i "${login[@]}" bash -c "$3" 2>&1
    done
    sleep 1
  done
  exit 3'
has_login() { grep -q '^has the login$' "$at/old.out"; }
replaced() {
  local now
  now=$(architect_of "$issue") && [ "$now" != "$1" ]
}
# as_replaced SESSION: the daemon starts another architect, and then a program with the login of SESSION runs the commands.
freshened() {
  in_cluster exec "deployment/$(system .daemon.deployment)" -- legion claims retry --claim "$1" --fresh-session \
    --config /etc/legion-config/legion.yaml --operator-token-file /etc/legion/operator-token >"$at/retry.out" 2>&1
}

as_replaced() {
  local pod claim waiter go=/tmp/$told
  pod=$(staging read "$issue" pod | jq -er .name) || return 1
  claim=$(staging read "$issue" claims | jq -er 'first(.[] | select(.role == "architect") | .agent)') || return 1
  in_cluster exec "$pod" --container roles -- bash -c "$with_login" bash "$1" "$go" "$(commands_of "$told")" >"$at/old.out" 2>"$at/old.err" &
  waiter=$!
  tell "Run the command sleep 50 in the foreground, and do nothing else. Then end your turn."
  comes 400 "a program in the pod has the login of the architect" has_login || return 1
  comes 900 "the daemon gives the architect a fresh session" freshened "$claim" || { sed 's/^/   | /' "$at/retry.out"; return 1; }
  comes 900 "the daemon started another architect" replaced "$1" || return 1
  in_cluster exec "$pod" --container roles -- touch "$go" || return 1
  wait "$waiter" || return 1
  jq -Rs . "$at/old.out" | keep "$at/said.json"
}

run_refused() {
  local foreign session
  another tree --spec-file "$texts/line.md"
  foreign=$made
  on tree runner start || unknown "the other tree was not started"
  comes 3000 "the architect registered the plan of $issue" plan_registered "$issue" || unknown "the architect of $issue registered no plan"
  line=$(staging read "$issue" work | planned_key) || unknown "nobody can read the task of $issue"
  make_other
  make_document || unknown "$wrong"
  comes 1200 "the implementer of $issue works" of_plan 'any(.launches[]; .session != null)' || unknown "no implementer of $issue works"
  comes 600 "the implementer of $issue called a tool" called_tool implementer || unknown "the implementer of $issue called no tool"
  session=$(staging read "$issue" work | jq -er '.plan.version as $version | [.attempts[] | select(.plan_version == $version) | .launches[].session // empty] | last') || unknown "the implementer has no session"
  refuses worker worker "$session" by_message . "$issue" implementer

  comes 1200 "$foreign has an architect" has_architect "$foreign" || unknown "$foreign has no architect"
  session=$(architect_of "$foreign") || unknown "$foreign has no architect"
  refuses "architect of another tree" tree-architect "$session" by_message tree "$foreign" architect

  session=$(architect_of "$issue") || unknown "$issue has no architect"
  refuses "replaced architect" replaced "$session" as_replaced "$session"
}

spec="$texts/line.md" made='' other='' document='' line='' wrong='' since=0 found=()
mark=mark-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
begin_run "agent-architect-$program-$case"
trap 'end_case $?' EXIT
trap 'end_case 129' HUP
trap 'end_case 130' INT
trap 'end_case 143' TERM
within 1200 "$issue has an architect" has_architect "$issue" || unknown "$issue has no architect"
within 300 "the architect runs $program" runs_program || unknown "the architect does not run $program: $(staging read "$issue" agents | jq -c 'map({role, program})')"
"run_$case"
conclude "$program $case" "$(printf '%s\n' "${found[@]}" | certain_first)"
