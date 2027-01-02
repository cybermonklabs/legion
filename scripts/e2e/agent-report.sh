#!/usr/bin/env bash
# One case of "a report arrives once" on staging, with a real agent.
#
#   agent-report.sh --program claude-code|omp --case CASE [--control CONTROL] --spec-file FILE --run-dir DIR
#   agent-report.sh --self-test
#
# The name after --program must be the program that the implementer runs: only the conversations of Claude Code and Oh My
# Pi can be read. CASE is through or other, the two controls, or lost-answer, killed, killed-daemon-down,
# killed-launcher, late-report, wait-lost-answer, wait-killed, wait-killed-daemon-down, wait-killed-launcher, refused,
# replaced, replaced-waiting, lost-disk-counted, lost-disk, lost-disk-unread, no-answer or no-answer-pull; the guide
# scripts/e2e/docs/agent-report.md says what each does. With CONTROL the run plants the fault of that name in the case,
# and passes when the judge sees it. AGENT_REPORT_HOLD is the seconds of the fault, of the watch after a lost pod, or of
# the watch after a save that gets no final answer.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

# declared_in WORK: the declared waits of the attempts in the file WORK, as Dispatch has them.
declared_in() { jq --slurpfile now "$1" '[.people.waits[] | .task_wait // empty | select(.attempt | IN($now[0][].id))]'; }
# at_work AGENTS: how many of the agents run. The architect comes back in a new pod without a task.
at_work() { jq --arg agents "$1" '[.[] | select(.agent | IN($agents / " " | .[]))] | length'; }
# The implementer's work as Dispatch records it: attempts, launches and the receipt of each, with its launch.
work_of() {
  jq '[.attempts[] | select(.definition.role == "implementer")
    | {id, launches: (.launches | length), receipt: (.report.id // null), from: (.report.launch // null), status: (.report.status // null),
      facts: (.report | if . then [.summary, .body, .commit, .pull_request.number] | map(. // "") else null end)}]' "$1"
}

matched_in() {
  jq --arg rules "$1" '[.[:($rules / " " | length)], ($rules / " ")] | transpose
    | map({(.[1]): (if .[1] | IN("report", "wait") then .[0].same else .[0].requests end)}) | add'
}
told_in() {
  jq '{worker: [.[] | select((.kind == "message" and (.text | test("A report that you saved was refused[.] The answer has the status [0-9]+: ")))
    or (.kind == "result" and (.text // "" | test("dispatch report: refused [(][0-9]+[)]: ")))) | .text]}'
}
# read_ask TEXT: true once the agent has read the ask block of the issue text TEXT. A plan cannot hold an ask block, so the
# task leads to the issue for it.
read_ask() {
  jq -e --arg ask "$(sed -n '/:::ask/{n;s/^ *//;p;}' "$1")" \
    '$ask != "" and any(.[]; (.kind == "result" or .kind == "message") and (.text // "" | contains($ask)))' >/dev/null
}
printed_in() { jq '[.[] | select(.kind == "result" and (.text // "" | contains("\"saved\":true"))) | .text]'; }
disk_of() { jq --arg running "$1" --arg program "$2" '{pod, agent: ($running == $program), reports}'; }
# saved_of WORKFLOW: the saved requests without those of an implementer that ran before the plan.
saved_of() { jq --slurpfile work "$1" '(.reports, .waits) |= map(select(.attempt | IN($work[0].before_plan[]?.id) | not))'; }
# own_waits_of WORKFLOW: the saved waits of the implementers. Another role in the pod can declare a wait too.
own_waits_of() {
  jq --slurpfile work "$1" '($work[0].attempts | map(select(.definition.role == "implementer").id)) as $own
    | {pod, waits: [.waits[] | select(.attempt | IN($own[]))]}'
}
stays_open() {
  jq -e 'any(.[]; .msg == "an ended task launch stays open in Dispatch" and (.reason // "" | test("^its launcher sends [1-9][0-9]* reports ")))' >/dev/null
}
held_in() {
  jq --arg pod "$1" --argjson grace "$2" '
    def when: try (sub("[.][0-9]+"; "") | fromdateiso8601) catch null;
    [.[] | select((.msg | tostring | contains("the pod of this update round is held")) and .pod == $pod)]
    | if . == [] then null else
        {pod: $pod, $grace, waited: ((.[-1].time | when) - (.[0].time | when)), reports: (.[-1].reportOwed // []), tasks: (.[-1].unfinishedTask // [])}
      end'
}

judge() {
  local file files=()
  for file in before during after later disk-before disk-during disk-after disk-end seen matched held told pod-before pod-after \
    daemon-gone; do
    files+=(--slurpfile "${file//-/_}" "$2/$file.json")
  done
  jq -rn --arg case "$1" "${files[@]}" '
    def which: {key, attempt, launch};
    def id: type == "string" and . != "";
    # The plan has one task for the implementer, so each further attempt is an agent that started again.
    def more: map(.id) != ($before[0] | map(.id));
    def reason:
      if type == "object" and (.code | id) and (.error | id) then [.code, (.error | gsub("[\n\r\t]"; "") | sub(" +$"; ""))] else null end;
    def told_reason:
      [split("\n")[]
        | select(contains("dispatch report: refused ") or startswith("A report that you saved was refused."))
        | (capture("dispatch report: refused [(][45][0-9]{2}[)]: (?<code>[A-Z][A-Z0-9_]*): (?<error>.+)$") | [.code, .error])
          // (capture("^A report that you saved was refused[.] The answer has the status [45][0-9]{2}: (?<body>.*)$") | .body
            | try (fromjson | reason) catch null)
          // null] |
      if length == 1 then .[0] else null end;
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
    ($case | startswith("killed")) as $killed |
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
          then "an agent started again while its report had no answer" else empty end),
        (if ($counted | not) and $disk.pod == $pod and any($waits[].key; IN($disk.reports[]?.key) | not)
          then "a saved report left the disk before it had an answer, so nobody can send it" else empty end)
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
      (if $killed and $disk.agent != false then "UNKNOWN the agent program did not end during the fault" else empty end),
      (if $case == "killed-daemon-down" and $daemon_gone[0] != true
        then "UNKNOWN nobody saw that the daemon was down when Dispatch had the report" else empty end),
      (if $case == "killed-launcher" and ($pod_after[0].ready != true or ([$pod_before[0], $pod_after[0]]
          | any(.restarts | type != "number") or .[1].restarts <= .[0].restarts))
        then "UNKNOWN the launcher did not start again during the fault" else empty end),
      (if $case == "replaced" then
        (if $held[0].pod != $pod or (any($held[0].reports[]?; startswith("implementer ")) | not)
          then "UNKNOWN no replacement of the pod was due and held for its report"
        elif $held[0].waited < $held[0].grace
          then "UNKNOWN the replacement was due for \($held[0].waited | floor) seconds, want the \($held[0].grace) of pod_update_grace_minutes" else empty end),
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

# judge_lost CASE DIR: the judge of the cases of a lost disk. The pod of the issue was deleted without a grace period,
# after Dispatch had the report (lost-disk-counted) or while the report was saved and had not reached Dispatch.
judge_lost() {
  local file files=()
  for file in during later between disk-during disk-end pod-before pod-after matched branch; do
    files+=(--slurpfile "${file//-/_}" "$2/$file.json")
  done
  jq -rn --arg case "$1" "${files[@]}" '
    def id: type == "string" and . != "";
    def runs: map({id, launches});
    ($during[0]) as $d | ($later[0]) as $l | ($between[0] // []) as $b | ($branch[0]) as $g |
    ($pod_before[0]) as $old | ($pod_after[0]) as $new | ($disk_end[0]) as $end |
    ($case == "lost-disk-counted") as $counted |
    ([$disk_during[0].reports[]? | select(.answer == null and (.attempt | IN($d[].id)))] | first) as $saved |
    [$l[] | select(.receipt != null)] as $receipts |
    ([$d[] | select(.id == $saved.attempt) | .launches] | first) as $lost |
    ([$l[] | select(.id == $saved.attempt) | .launches] | first) as $now |
    def unmet: ($matched[0] | type) != "object" or $matched[0] == {} or any($matched[0][]; . < 1);
    [
      (if unmet then "UNKNOWN the fault met no request of the issue" else empty end),
      (if ($old.uid | id | not) then "UNKNOWN the pod before the loss is missing" else empty end),
      (if $new != null and $new.uid == $old.uid then "UNKNOWN the pod was not lost" else empty end),
      (if $case != "lost-disk" and $b == [] then "UNKNOWN nobody watched Dispatch after the loss" else empty end),
      (if $case == "lost-disk-unread" and all($b[]; .agents == null)
        then "UNKNOWN nobody read the agents of the pod while Dispatch could not be read" else empty end),
      (if $counted then
        (if [$d[] | select(.receipt != null)] | length != 1 then "UNKNOWN Dispatch had no report before the loss" else empty end)
      else
        (if $saved == null then "UNKNOWN the lost disk had no saved report without an answer" else empty end),
        (if any($d[]; .receipt != null) then "UNKNOWN the fault did not keep the report from Dispatch" else empty end),
        (if ($saved.facts[3]? | type) != "number" or ($g.head | id | not)
          then "UNKNOWN the pull request of the saved report, or its head at the loss, is missing" else empty end),
        (if $receipts != [] and ($g.status | id | not) then "UNKNOWN nobody compared the new commit with the last pushed one" else empty end),
        (if ($end.pod | id | not) or ($end.reports | type) != "array"
          then "UNKNOWN the disk of the pod after the loss cannot be read" else empty end),
        (if any($end.reports[]?; .key == $saved.key)
          then "UNKNOWN the saved report is on the disk of the new pod, so the disk was not lost" else empty end)
      end),
      (if any($receipts[]; .status == null or .from == null or (.facts | type) != "array")
        then "UNKNOWN the status, the launch or the facts of a receipt are missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[]
    else
      (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports, want one" else empty end),
      ($receipts[] | select(.status | IN("accepted", "applied") | not) | "Dispatch has the report as \(.status)"),
      if $counted then
        (if any($b[].work, $l; runs != ($d | runs)) then "an agent started again after the pod was lost, though Dispatch had its report" else empty end),
        (if ($l | map(.receipt)) != ($d | map(.receipt)) then "the receipt changed after the pod was lost" else empty end)
      else
        (if $case == "lost-disk-unread" and any($b[]; (.work | runs) != ($d | runs) or .agents > 0)
          then "an agent started while Dispatch could not be read" else empty end),
        (if ($l | map(.id)) != ($d | map(.id)) then "a second attempt started after the pod was lost"
        elif $now != $lost + 1 then "\($now - $lost) agents started after the pod was lost, want one" else empty end),
        ($receipts[] |
          (if .id != $saved.attempt or .from != $lost + 1
            then "the report is from launch \(.from) of \(.id), not from the agent that started after the loss" else empty end),
          (if .facts[3] != $saved.facts[3]
            then "the new agent reports the pull request \(.facts[3]), not \($saved.facts[3]) of the lost one" else empty end),
          (if $g.status | IN("identical", "ahead") | not
            then "the commit of the new agent does not continue from the last pushed one (GitHub: \($g.status))" else empty end))
      end
    end'
}

# judge_late CASE DIR: the judge of the cases of a report with no final answer. Dispatch refused each connection of the
# pod (no-answer), or the report named a pull request that does not exist (no-answer-pull). The daemon was read after the
# watch and again after its restart.
judge_late() {
  local file files=()
  for file in during later disk-during published-before published-after printed matched; do
    files+=(--slurpfile "${file//-/_}" "$2/$file.json")
  done
  jq -rn --arg case "$1" "${files[@]}" '
    def id: type == "string" and . != "";
    def when: try (sub("[.][0-9]+"; "") | fromdateiso8601) catch null;
    def unmet: ($matched[0] | type) != "object" or $matched[0] == {} or any($matched[0][]; . < 1);
    def read: (.published | type) == "array" and (.at | type) == "number";
    def notices: [.published[]? | select(.to | strings | test("(^|-)architect$")) | .text = (.payload.reason? // null)
      | select(.text | strings | contains("has no final answer yet"))];
    def took: (.status | type) == "number" and .status >= 200 and .status <= 299;
    ($during[0]) as $d | ($later[0]) as $l | ($published_before[0]) as $before | ($published_after[0]) as $after |
    ([$disk_during[0].reports[]? | select(.answer == null and (.attempt | IN($d[]?.id)))] | first) as $saved |
    ($saved.saved_at | if type == "string" then when else null end) as $at |
    ($before | notices) as $first | ([$first[] | select(took) | .key] | unique) as $taken |
    ([([$first[].key | sub(":r[0-9]+$"; "")] | unique | length), ($taken | length)] | max) as $messages |
    [$after | notices | .[] | select(.key | IN($first[].key) | not)] as $second |
    [$l[]? | select(.receipt != null)] as $receipts |
    [
      (if unmet then "UNKNOWN the fault met no request of the issue" else empty end),
      (if ($saved.key | id | not) then "UNKNOWN the pod had no saved report without an answer"
        elif $at == null then "UNKNOWN the time of the save is missing" else empty end),
      (if ($before | read | not) or ($after | read | not) then "UNKNOWN nobody read what the daemon sent"
        elif $at != null and $before.at < $at + 1800 then "UNKNOWN the daemon was read before 30 minutes after the save"
        else empty end),
      (if ($printed[0] | type) != "array" then "UNKNOWN nobody read what the command printed" else empty end),
      (if any($d[]?; .receipt != null) then "UNKNOWN Dispatch had the report before the daemon restarted" else empty end),
      (if any($receipts[]; .status == null or .from == null or (.facts | type) != "array")
        then "UNKNOWN the status, the launch or the facts of a receipt are missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[]
    else
      (if $first == [] then "the architect heard nothing of the report in \(($before.at - $at) / 60 | floor) minutes after its save"
        elif $messages > 1 then "the architect got \($messages) messages about the report, want one"
        elif $taken == [] then "Envoy took no message to the architect" else empty end),
      ($first[] | select(.at < $at + 1770) | "the architect heard at \(.at | floor | todate), before 30 minutes after the save at \($saved.saved_at)"),
      ($first[] | select(.text | test("The last try: [^ ]") | not) | "the message to the architect does not give the last error"),
      (if $second != [] then "a second message about the report came after the daemon restarted" else empty end),
      (if all($printed[0][]; contains("\"key\":\"\($saved.key)\"") and test("dispatch report: (?!refused [(])") | not)
        then "dispatch report did not print the error when it saved the report" else empty end),
      if $case == "no-answer" then
        (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports after the fault, want one" else empty end),
        ($receipts[] |
          (if .status | IN("accepted", "applied") | not then "Dispatch has the report as \(.status)" else empty end),
          (if .id != $saved.attempt or .from != $saved.launch
            then "the receipt is from launch \(.from) of \(.id), and the report from another" else empty end),
          (if .facts != $saved.facts then "Dispatch has other facts than the report that was saved" else empty end))
      else
        (if any($receipts[]; .facts == $saved.facts) then "Dispatch took the report with a pull request that does not exist" else empty end)
      end
    end'
}

# judge_waiting DIR: the judge of replaced-waiting. The pod was due to be replaced while its agent waited in the middle of its
# task, with no report to send.
judge_waiting() {
  local file files=()
  for file in during later disk-before disk-during disk-end waits-during held matched; do
    files+=(--slurpfile "${file//-/_}" "$1/$file.json")
  done
  jq -rn "${files[@]}" '
    def id: type == "string" and . != "";
    ($during[0]) as $d | ($later[0]) as $l | ($disk_before[0].pod) as $pod | ($disk_during[0].pod) as $now |
    [$l[]? | select(.receipt != null)] as $receipts |
    def unmet: ($matched[0] | type) != "object" or $matched[0] == {} or any($matched[0][]; . < 1);
    if ($pod | id) and ($now | id) and $pod != $now and all($d[]; .receipt == null)
      then "the pod was replaced while its agent had an unfinished task"
    else
    [
      (if [$pod, $now, $disk_end[0].pod] | all(id) | not then "UNKNOWN the ID of the pod is missing" else empty end),
      (if unmet then "UNKNOWN the run met no request of the issue" else empty end),
      (if any($d[]; .receipt != null) then "UNKNOWN the task had ended before the pod had waited long enough" else empty end),
      (if any($waits_during[0][]?; .current and .ended_at == null) | not then "UNKNOWN no declared wait of the agent stood" else empty end),
      (if $held[0].pod != $pod or (any($held[0].tasks[]?; startswith("implementer ")) | not)
        then "UNKNOWN no replacement of the pod was due and held for the unfinished task"
      elif $held[0].reports != [] then "UNKNOWN a report held the pod too: \($held[0].reports | tojson)"
      elif $held[0].waited < $held[0].grace
        then "UNKNOWN the replacement was due for \($held[0].waited | floor) seconds, want the \($held[0].grace) of pod_update_grace_minutes" else empty end),
      (if any($receipts[]; .status == null) then "UNKNOWN the status of a receipt is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[]
    else
      (if any($d[]; .launches != 1) or ($d | length) != 1 then "an agent started again while it waited"
      elif any($l[]; .launches != 1) or ($l | length) != 1 then "an agent started again before its task had ended" else empty end),
      (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports, want one" else empty end),
      ($receipts[] | select(.status | IN("accepted", "applied") | not) | "Dispatch has the report as \(.status)"),
      (if ($receipts | length) == 1 and $disk_end[0].pod == $pod then "the pod was not replaced after the task had ended" else empty end)
    end end'
}

# judge_declared CASE DIR: the judge of wait-lost-answer and wait-killed. A declared wait was saved, and then the answer of
# Dispatch was lost, or the agent was killed before the wait reached Dispatch.
judge_declared() {
  local file files=()
  for file in during woke later waits-during waits-after disk-waits-before disk-waits-during disk-waits-after disk-during matched \
    pod-before pod-after daemon-gone; do
    files+=(--slurpfile "${file//-/_}" "$2/$file.json")
  done
  jq -rn --arg case "$1" "${files[@]}" '
    def id: type == "string" and . != "";
    def when: try (sub("[.][0-9]+"; "") | fromdateiso8601) catch null;
    def said: {waiting_on, wake_at: (.wake_at | when), own_job};
    def unmet: ($matched[0] | type) != "object" or $matched[0] == {} or any($matched[0][]; . < 1);
    ($during[0]) as $d | ($later[0]) as $l | ($case != "wait-lost-answer") as $killed |
    ([$disk_waits_before[0].waits[]? | select(.attempt | IN($d[]?.id))] | first) as $saved |
    ([$disk_waits_during[0].waits[]? | select(.key == $saved.key)] | first) as $kept |
    ([$disk_waits_after[0].waits[]? | select(.key == $saved.key)] | first) as $answered |
    ($answered.answer // "null" | fromjson? // {}) as $answer |
    [$waits_during[0][]? | select(.attempt == $saved.attempt and .launch == $saved.launch)] as $early |
    [$waits_after[0][]? | select(.attempt == $saved.attempt and .launch == $saved.launch)] as $stored |
    [$l[]? | select(.receipt != null)] as $receipts |
    ([$disk_waits_before[0], $disk_waits_during[0], $disk_during[0]] | all(.pod == $disk_waits_before[0].pod and (.pod | id))) as $same |
    [
      if $same and ($saved.key | id) then
        (if any($d[]; .id == $saved.attempt and .launches > $saved.launch) then "an agent started again while the wait had no answer" else empty end),
        (if $killed and $early == [] and $kept == null then "the saved wait left the disk before it had an answer, so nobody can send it" else empty end)
      else empty end
    ] as $first |
    [
      (if unmet then "UNKNOWN the fault met no wait of the issue" else empty end),
      (if ($saved.key | id | not) then "UNKNOWN the pod had no saved wait"
        elif ($saved.wait.task_wait.wake_at | when) == null then "UNKNOWN the time of the saved wait is missing" else empty end),
      (if ($disk_waits_before[0].pod | id | not) or any($disk_waits_during[0], $disk_waits_after[0]; .pod != $disk_waits_before[0].pod)
        then "UNKNOWN the pod changed" else empty end),
      (if $killed and $early != [] then "UNKNOWN the fault did not keep the wait from Dispatch"
        elif ($killed | not) and $early == [] then "UNKNOWN Dispatch did not take the wait during the fault" else empty end),
      (if $killed and $disk_during[0].agent != false then "UNKNOWN the agent program did not end during the fault" else empty end),
      (if $case == "wait-killed-daemon-down" and $daemon_gone[0] != true
        then "UNKNOWN nobody saw that the daemon was down when Dispatch had the wait" else empty end),
      (if $case == "wait-killed-launcher" and ($pod_after[0].ready != true or ([$pod_before[0], $pod_after[0]]
          | any(.restarts | type != "number") or .[1].restarts <= .[0].restarts))
        then "UNKNOWN the launcher did not start again during the fault" else empty end),
      (if any($receipts[]; .status == null) then "UNKNOWN the status of a receipt is missing" else empty end)
    ] as $missing |
    if $first != [] then $first[]
    elif $missing != [] then $missing[]
    else
      (if $woke[0] != null and $woke[0] + 10 < ($saved.wait.task_wait.wake_at | when) then "an agent started again before its wait was over" else empty end),
      (if $answered != null and $answered.answer == null then "the wait still has no answer"
        elif $answer.code != null then "Dispatch refused the wait: \($answer.code)" else empty end),
      (if ($stored | length) != 1 then "Dispatch has \($stored | length) waits of this start, want one"
        elif $stored[0].id != $saved.key then "Dispatch has another wait than the one that was saved"
        elif ($stored[0] | said) != ($saved.wait.task_wait | said) then "Dispatch has the wait with other words or another time than the saved one" else empty end),
      (if ($killed | not) and $matched[0].wait < 2 and $answered.answer == null then "the wait was not sent again after its answer was lost" else empty end),
      (if ($l | length) != ($d | length) then "a second attempt started" else empty end),
      (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports after the wait, want one" else empty end),
      ($receipts[] | select($killed and .id == $saved.attempt and .from <= $saved.launch) | "the report is from the launch whose agent was killed"),
      ($receipts[] | select(.status | IN("accepted", "applied") | not) | "Dispatch has the report as \(.status)")
    end'
}

# judge_ended DIR: the judge of late-report. The launch ended in Dispatch while its report was saved and had no answer.
judge_ended() {
  local file files=()
  for file in during later disk-during seen starts pod-before pod-after matched; do
    files+=(--slurpfile "${file//-/_}" "$1/$file.json")
  done
  jq -rn "${files[@]}" '
    def id: type == "string" and . != "";
    ($during[0]) as $d | ($later[0]) as $l | ($pod_before[0].uid) as $pod |
    ([$disk_during[0].reports[]? | select(.answer == null and (.attempt | IN($d[].id)))] | first) as $saved |
    ([$seen[0][]? | select(.key == $saved.key and .answer != null) | .answer | fromjson? // {}] | last) as $answer |
    [$l[] | select(.receipt != null)] as $receipts |
    [$starts[0][]? | select(.text != null and .refused == null) | .text] as $given |
    def unmet: ($matched[0] | type) != "object" or $matched[0] == {} or any($matched[0][]; . < 1);
    [
      (if unmet then "UNKNOWN the fault met no request of the issue" else empty end),
      (if $saved == null then "UNKNOWN no saved report waited when the launch ended" else empty end),
      (if any($d[]; .receipt != null) then "UNKNOWN the fault did not keep the report from Dispatch" else empty end),
      (if ($pod | id | not) or $disk_during[0].pod != $pod or $pod_after[0].uid != $pod
        then "UNKNOWN the pod changed, so no agent could get the file of the report" else empty end),
      (if ($saved.facts[2]? | id | not) or ($saved.facts[3]? | type) != "number" or any($receipts[]; (.facts | type) != "array")
        then "UNKNOWN the commit or the pull request of a report is missing" else empty end),
      (if $given == [] then "UNKNOWN nobody read how an agent got its task" else empty end)
    ] as $missing |
    if $missing != [] then $missing[]
    else
      (if $answer == null then "the late report has no answer, though Dispatch could be reached"
      elif $answer.status != "historical" then "Dispatch has the late report as \($answer.status), want historical" else empty end),
      (if ($l | map(.id)) != ($d | map(.id)) then "a second attempt started after the launch ended"
      elif any($l[]; .launches != 2) then "\([$l[].launches - 1] | add) agents started after the launch ended, want one" else empty end),
      (if any($given[]; contains("An earlier start of this work saved a report that does not count.") and contains("/\($saved.key).json")) | not
        then "the next agent did not get the file of the late report with its task" else empty end),
      (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports, want one" else empty end),
      ($receipts[] |
        (if .status | IN("accepted", "applied") | not then "Dispatch has the report of the next agent as \(.status)" else empty end),
        (if .from != 2 then "the report is from launch \(.from), not from the agent that started after the end" else empty end),
        (if .facts[2:4] != $saved.facts[2:4]
          then "the next agent did the work again: its report names \(.facts[2:4] | tojson), and the late one \($saved.facts[2:4] | tojson)" else empty end))
    end'
}

# judge_heard DIR: the architect got one message of Dispatch about each refused report, with Dispatch's reason.
judge_heard() {
  jq -rn --slurpfile seen "$1/seen.json" --slurpfile heard "$1/heard.json" --slurpfile work "$1/workflow.json" '
    def plain: gsub("[\n\r\t]"; "") | sub(" +$"; "");
    [$seen[0][]? | select(.answer != null) | . + {said: (.answer | fromjson? // {})} | select(.said.code? != null)] | unique_by(.key) as $refused |
    [$heard[0][]? | select(.text | startswith("Dispatch refused the saved report for "))
      | select(.text | [capture(", attempt (?<attempt>[^,]+),").attempt | select(IN($work[0].before_plan[]?.id))] == [])] as $told |
    if ($heard[0] | type) != "array" then "UNKNOWN nobody read what Dispatch sent to the architect"
    elif ($told | length) != ($refused | length)
      then "the architect was told \($told | length) times of \($refused | length) refused reports, want once for each"
    elif ([$told[].text | capture(", attempt (?<attempt>[^,]+), launch (?<launch>[0-9]+) [(](?<code>[^)]+)[)][.] (?<error>.+)$"; "m")
        | [.attempt, (.launch | tonumber), .code, (.error | plain)]] | sort) != ([$refused[] | [.attempt, .launch, .said.code, (.said.error | plain)]] | sort)
      then "a message to the architect does not give Dispatch\u0027s reason, expected codes \([$refused[].said.code] | join(", "))"
    else
      first($told[] | select(.state | IN("sent", "queued") | not)
        | "the architect was told nothing: the delivery of Dispatch\u0027s message is \(.state), \(.error // "without an error" | .[:200])")
    end'
}

judge_senders() {
  jq -r '
    def many(what): map(what) | unique | length > 1;
    if type != "array" or all(.[]; .kind != "report") then "UNKNOWN nobody saw a report on its way to Dispatch"
    elif any(.[]; .from == null or (.own and .run == null) or .launch != null and .attempt == null
        or .launch == null and (.attempt != null or .kind != "wait"))
      then "UNKNOWN the sender, the launch or the login of a request with a report or a wait is missing"
    else
      (map(select(.own | not) | .from) | unique[] | "\(.) sent a report or a wait, and it is no pod of the issue"),
      (map(select(.own)) |
        (group_by(.key)[] | select(many(.run)) | "two runs of the agent sent the \(.[0].kind) \(.[0].key)"),
        (group_by([.attempt, .run])[] | select(many(.launch)) | "one run of the agent sent what two launches of \(.[0].attempt) saved"))
    end' "$1/sent.json"
}

judge_planted() {
  local want rest
  case $1 in
    unsaved) want='so nobody can send it$' ;;
    told-twice) want='^the architect got 2 messages about the report, want one$' ;;
    end-pod) want='^the pod was replaced while its (report had no answer|agent had an unfinished task)$' ;;
    daemon-sends) want='and it is no pod of the issue$' ;;
    next-run-sends) want='^(two runs of the agent sent the report|one run of the agent sent what two launches) ' ;;
  esac
  if grep '^UNKNOWN' <<<"$2"; then
    return
  elif ! grep -qE "$want" <<<"$2"; then
    printf 'the judge did not see the planted fault, and said: %s\n' "${2:-nothing}"
  elif [[ $1 != unsaved && $1 != end-pod ]] && rest=$(grep -vE "$want" <<<"$2"); then
    printf '%s\n' "$rest"
  fi
}

# arrived DIR: Dispatch has the wait, or a report of the launch, that was deleted from the disk.
arrived() {
  jq -e --slurpfile old "$1/disk-waits-before.json" 'any(.[]?; .id == $old[0].waits[0].key)' "$1/waits-after.json" >/dev/null ||
    jq -e --slurpfile old "$1/disk-before.json" \
      'any(.[]; . as $now | $now.receipt != null and any($old[0].reports[]?; .answer == null and .attempt == $now.id and .launch == $now.from))' \
      "$1/later.json" >/dev/null
}

worst() { grep -v '^UNKNOWN' <<<"$1" || printf '%s\n' "$1"; }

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
    put seen held daemon-gone pod-before pod-after null
    put matched '{"pod":2,"report":1}'
    case $1 in
      lost-answer)
        put during "$counts"
        put matched '{"report":2}'
        ;;
      killed*) put disk-during '{"pod":"p","agent":false,"reports":['"$waits"']}' ;;&
      killed-daemon-down) put daemon-gone true ;;
      killed-launcher)
        put pod-before '{"uid":"p","restarts":0,"ready":true}'
        put pod-after '{"uid":"p","restarts":1,"ready":true}'
        ;;
      refused)
        put after later "$unsent"
        put seen "[$(report k "$no")]"
        put told '{"worker":["dispatch report: refused (400): REPORT_INVALID: no head"]}'
        ;;
      replaced)
        put held '{"pod":"p","grace":1800,"waited":1900,"reports":["implementer a"],"tasks":["implementer a"]}'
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
  local punct='{"code":"REPORT_INVALID","error":"bad } branch\n\"one\" "}'
  local why="does not give Dispatch's reason" first='dispatch report: refused (400): '
  local prompt='A report that you saved was refused. The answer has the status 400: '
  shown() { jq -r --arg first "$first" '"\($first)\(.code): \(.error | gsub("\n"; "") | sub(" $"; ""))"' <<<"$1"; }
  told() { jq -cn --args '{worker: $ARGS.positional}' "$@"; }
  local both
  both="[$(report k "$no"),$(report l "$no2")]"
  expect refused "$why" told.json "$(told "$(shown "$no")"$'\n'"dispatch report: refused (unknown): $no2")"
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
  expect refused "" seen.json "$both" told.json "$(told "$prompt$no2" "$(shown "$no")")"
  expect refused "$why" seen.json "$both" told.json "$(told "$(shown "$no")" "$prompt$no")"
  expect refused "$why" seen.json "$both" told.json "$(told "$prompt$no2" "$(shown "$no2")")"
  expect refused "$why" seen.json "[$(report k "$no"),$(report l "$longer")]" told.json "$(told "$(shown "$longer")" "$prompt$longer")"
  expect refused "" seen.json "[$(report k "$punct")]" told.json "$(told "$prompt$punct"$'\n\nThe report is still in the file `x`. Do not do the work again.')"
  expect refused "" told.json "$(told $'{"saved":true}\n'"$(shown "$no")"$'\n')"
  expect refused "" told.json "$(told "rc=1 $(shown "$no")")"
  expect refused "$why" told.json "$(told "$(shown "$no2")"$'\n'"$no")"
  expect refused "$why" told.json "$(told "$prompt"'not JSON'"$no")"
  expect refused "$why" told.json "$(told "$(shown "$no")$no2")"
  expect refused "$why" told.json "$(told "$(shown "$no2")"$'\n'"$(shown "$no")")"
  expect refused "$why" told.json "$(told "dispatch report: refused (unknown): $no")"
  expect refused "$why" told.json "$(told "${first}no head: REPORT_INVALID")"
  expect refused "$why" told.json "$(told "$first$no")"
  expect refused "" seen.json "[$(report k "$punct")]" told.json "$(told "$(shown "$punct")")"
  expect refused "$why" told.json "$(told "$prompt"'{"code":"REPORT_INVALID","error":"unexpected","context":"no head"}')"
  expect killed "Dispatch has other facts" after.json "${counts/'"facts":["k"]'/'"facts":["wrong"]'}" later.json "${counts/'"facts":["k"]'/'"facts":["wrong"]'}"
  expect killed "Dispatch has other facts" later.json "${counts/'"facts":["k"]'/'"facts":["changed"]'}"
  expect lost-answer "Dispatch has other facts" during.json "${counts/'"facts":["k"]'/'"facts":["earlier"]'}"
  expect lost-answer "from launch 2" during.json "${counts/'"from":1'/'"from":2'}"
  expect lost-answer "as historical" during.json "${counts/applied/historical}"
  expect lost-answer "UNKNOWN the status" during.json "$(jq -c 'del(.[0].from)' <<<"$counts")"
  expect lost-answer "UNKNOWN the status" during.json "$(jq -c 'del(.[0].status)' <<<"$counts")"
  expect lost-answer "UNKNOWN the facts" during.json "$(jq -c 'del(.[0].facts)' <<<"$counts")"
  expect killed "UNKNOWN the facts" later.json "$(jq -c 'del(.[0].facts)' <<<"$counts")"
  for each in through other lost-answer killed killed-daemon-down killed-launcher refused replaced; do
    expect "$each" ""
    expect "$each" "UNKNOWN the fault met no request" matched.json '{"pod":2,"report":0}'
  done
  expect through "Dispatch has 0 reports" later.json "$unsent"
  expect other "a report did not count" later.json "${counts/applied/historical}"
  expect through "a report did not count" later.json "${counts/'"launches":1'/'"launches":2'}"
  for each in through other; do expect "$each" "an agent started again" later.json "${counts%]},$another]"; done
  for each in lost-answer killed killed-daemon-down killed-launcher replaced; do
    expect "$each" "an agent started again for work" later.json "${counts%]},$another]"
    expect "$each" "an agent started again while" during.json "${unsent%]},$another]" after.json "${counts%]},$another]" later.json "${counts%]},$another]"
  done
  expect lost-answer "an agent started again while" during.json "${counts/'"launches":1'/'"launches":2'}"
  expect replaced "the pod was replaced while" disk-during.json '{"pod":"q","reports":[]}' held.json null
  expect killed "an agent started again while" during.json '[{"id":"a","launches":2,"receipt":null}]'
  expect replaced "UNKNOWN the ID of the pod" disk-during.json '{"reports":['"$waits"']}'
  expect killed "UNKNOWN the ID of the pod" disk-after.json '{"pod":null,"reports":[]}'
  for each in killed killed-daemon-down killed-launcher refused; do
    expect "$each" "a saved report left the disk before it had an answer" disk-during.json '{"pod":"p","agent":false,"reports":[]}'
  done
  expect lost-answer "UNKNOWN the saved report" disk-during.json '{"pod":"p","reports":[]}'
  expect killed-daemon-down "Dispatch has 0 reports" after.json "$unsent"
  expect killed-daemon-down "UNKNOWN nobody saw that the daemon was down" daemon-gone.json null
  expect killed-daemon-down "UNKNOWN nobody saw that the daemon was down" daemon-gone.json false
  expect killed-launcher "Dispatch has 0 reports" after.json "$unsent" later.json "$unsent"
  expect killed-launcher "UNKNOWN the launcher did not start again" pod-after.json '{"uid":"p","restarts":0,"ready":true}'
  expect killed-launcher "UNKNOWN the launcher did not start again" pod-after.json '{"uid":"p","restarts":1,"ready":false}'
  expect killed-launcher "UNKNOWN the launcher did not start again" pod-before.json null
  expect killed-launcher "UNKNOWN the pod changed during" disk-during.json '{"pod":"q","reports":[]}' pod-after.json '{"uid":"q","restarts":1,"ready":true}'
  expect killed "UNKNOWN the saved report" disk-during.json '{"pod":"p","agent":false,"reports":['"${waits/'"launch":1'/'"launch":2'}"']}'
  expect refused "UNKNOWN the pod changed during" disk-during.json '{"pod":"q","reports":['"$waits"']}'
  expect killed "UNKNOWN the fault did not keep" during.json "$counts"
  expect lost-answer "UNKNOWN Dispatch did not take" during.json "$unsent"
  expect killed "UNKNOWN the status" after.json '[{"id":"a","launches":1,"receipt":"r","from":1}]'
  expect killed "UNKNOWN the status" after.json '[{"id":"a","launches":1,"receipt":"r","status":"applied"}]'
  expect killed "UNKNOWN the agent program did not end" disk-during.json '{"pod":"p","agent":true,"reports":['"$waits"']}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"p","grace":1800,"waited":1900,"reports":[],"tasks":["implementer a"]}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"p","grace":1800,"waited":1900,"reports":["tester b"],"tasks":["implementer a"]}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"q","grace":1800,"waited":1900,"reports":["implementer a"]}'
  expect replaced "" held.json '{"pod":"p","grace":1800,"waited":1900,"reports":["tester b","implementer a"]}'
  expect replaced "UNKNOWN the replacement was due for 1799 seconds" held.json '{"pod":"p","grace":1800,"waited":1799.9,"reports":["implementer a"]}'
  expect replaced "UNKNOWN which came first" disk-after.json '{"pod":"q","reports":[]}'
  expect replaced "UNKNOWN the pod after the answer" disk-end.json '{"pod":"q"}'
  expect refused "UNKNOWN nobody saw" seen.json "[$(report k null)]"
  expect refused "UNKNOWN nobody saw" seen.json "[$(report l "$no")]"
  expect refused "UNKNOWN what the worker was told" told.json '{}'
  expect killed "a report still has no answer" disk-after.json '{"pod":"p","reports":['"$waits"']}'
  expect replaced "was not replaced after" disk-end.json '{"pod":"p","reports":[]}'
  expect replaced "no answer on the new pod" disk-end.json '{"pod":"q","reports":['"$waits"']}'
  expect refused "worker was told 0 times of 1" told.json '{"worker":[]}'
  expect refused "" seen.json "[$(report k "$no"),$(report l "$no")]" told.json "$(told "$(shown "$no")" "$prompt$no")"
  expect refused "does not give Dispatch's reason" told.json '{"worker":["REPORT_INVALID"]}'
  expect refused "does not give Dispatch's reason" told.json '{"worker":["no head"]}'
  # hearing WANTED-WORDS [MESSAGE]...: as expect, for what the architect heard of the two refused reports.
  hearing() {
    local said
    put seen "$both"
    put workflow '{"before_plan":[{"id":"z"}]}'
    printf '%s' "${*:2}" | jq -s . >"$work/heard.json"
    said=$(judge_heard "$work")
    if { [ -z "$1" ] && [ -n "$said" ]; } || [[ $said != *"$1"* ]]; then
      printf 'FAIL self-test, what the architect heard, want "%s", got "%s"\n' "$1" "$said" >&2
      faults=1
    fi
  }
  # refusal CODE ERROR [STATE]: a message of Dispatch to the architect.
  refusal() { jq -cn --arg text "Dispatch refused the saved report for T-1, attempt a, launch 1 ($1). $2" --arg state "${3:-sent}" '{at: "t", $text, $state, error: null}'; }
  local told1 told2
  told1=$(refusal REPORT_INVALID "no head") told2=$(refusal REPORT_DENIED "wrong repository" queued)
  hearing "" "$told1" "$told2" '{"at":"t","text":"another","state":"failed"}'
  hearing "" "$told1" "$told2" "${told1/attempt a/attempt z}"
  hearing "the architect was told 1 times of 2" "$told1"
  hearing "the architect was told 3 times of 2" "$told1" "$told2" "$told2"
  hearing "a message to the architect does not give" "$told1" "$told1"
  hearing "a message to the architect does not give" "$told1" "$(refusal REPORT_DENIED "no")"
  hearing "the delivery of Dispatch's message is failed" "$told1" "$(refusal REPORT_DENIED "wrong repository" failed)"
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
  put workflow '{"before_plan":[{"id":"z"}]}'
  same "what the agents of the plan saved" \
    "$(saved_of "$work/workflow.json" <<<'{"pod":"p","reports":[{"attempt":"a"},{"attempt":"z"}],"waits":[{"attempt":"z"},{"attempt":"b"}]}' | jq -c .)" \
    '{"pod":"p","reports":[{"attempt":"a"}],"waits":[{"attempt":"b"}]}'
  put workflow '{"attempts":[{"id":"l","definition":{"role":"planner"}},{"id":"a","definition":{"role":"implementer"}}]}'
  same "the wait of a planner in the same pod" \
    "$(own_waits_of "$work/workflow.json" <<<'{"pod":"p","reports":[],"waits":[{"attempt":"l"},{"attempt":"a"}]}' | jq -c .)" \
    '{"pod":"p","waits":[{"attempt":"a"}]}'
  put heard null
  same "a list of comments that nobody read" "$(judge_heard "$work")" "UNKNOWN nobody read what Dispatch sent to the architect"
  printf '[{"id":"a"}]' >"$work/now.json"
  same "the waits of an answer of Dispatch" \
    "$(declared_in "$work/now.json" <<<'{"people":{"waits":[{"id":"q","ask_id":"k"},{"id":"v","task_wait":{"id":"v","attempt":"b"}},{"id":"w","task_wait":{"id":"w","attempt":"a"}}]}}' | jq -c 'map(.id)')" '["w"]'
  same "the waits of an answer without them" "$(declared_in "$work/now.json" <<<'{"waits":[]}' 2>/dev/null || echo unread)" unread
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
  local issue_text="$root/scripts/e2e/agent-report-texts/refused.md"
  knows() { if read_ask "$issue_text" <<<"[$1]"; then echo yes; else echo no; fi; }
  same "the ask block that the agent read" "$(knows "$(jq -Rsc '{kind: "result", id: 1, text: .}' "$issue_text")")" yes
  same "a task that leads to the issue for its ask block" "$(knows "$(said result 1 'Do the steps of the spec. The summary is the ask block there.')")" no
  same "an ask block that the agent wrote itself" "$(knows "$(said call 1 'Which file name is right?'),$(said answer 2 'Which file name is right?')")" no
  same "what the worker was told" \
    "$(told_in <<<"[$(said message 1 "$refusal"),$(said answer 2 "$refusal"),$(said result 3 "$first$no"),$(said result 4 'dispatch report: saved')]" | jq -c .)" \
    "$(told "$refusal" "$first$no" | jq -c .)"
  late() { said message "$1" "$2" | jq -c --arg name "${3:-async-result}" '.name = $name'; }
  talked() { with_late_results <<<"[$1]" | "${@:2}"; }
  local kept='{"key":"k","saved":true}' job='[backgrounded as dispatch-report (incoming message), no deadline; result arrives as follow-up; never poll]' ended='Background job dispatch-report (dispatch report) has completed.'
  same "what a command printed in the background" \
    "$(talked "$(said result 1 "$job"),$(said result 2 "first lines"$'\n'"${job/dispatch-report/dispatch-report-2}"),$(late 3 "$ended"$'\n'"1 $kept"),$(late 4 "$ended"$'\n'"again $kept"),$(late 5 "── Job dispatch-report-2 (x) ──"$'\n'"2 $kept")" printed_in | jq -r 'map(split("\n")[1]) | join(" and ")')" \
    "1 $kept and 2 $kept"
  local both_ended=$'2 background jobs have completed.\n\n── Job dispatch-report-2 (x) ──\n'"${first}no head"$'\n\n── Job dispatch-report (y) ──\nsaved'
  same "two commands in one message" \
    "$(talked "$(said result 1 "$job"),$(said result 2 "${job/dispatch-report/dispatch-report-2}"),$(late 3 "$both_ended")" told_in | jq -c '.worker | map(contains("no head"))')" '[true]'
  same "a name of a job that came again" "$(talked "$(said result 1 "$job"),$(said result 2 "$job"),$(late 3 "$ended"$'\n'"$first$no")" told_in | jq '.worker | length')" 1
  same "a refusal before the background" "$(talked "$(said result 1 "$first$no"$'\n'"$job")" told_in | jq -c .worker)" "$(told "$first$no" | jq -c .worker)"
  same "what came from elsewhere" "$(talked "$(late 1 "$ended $kept"),$(said result 2 "$job"),$(late 3 "$ended $kept" envoy-message),$(late 4 "Background job dispatch-report-2 (x) $kept"),$(said call 5 "$kept"),$(said answer 6 "$kept")" printed_in | jq -c .)" '[]'
  same "a refusal in the background" "$(talked "$(said result 1 "$job"),$(late 2 "$ended"$'\n'"$first$no")" told_in | jq '.worker | length')" 1
  talked_start() {
    local conversation="[$1]" issue=T-1
    staging() { [ "$*" = "read T-1 conversation" ] && printf '%s' "$conversation"; }
    if began; then echo yes; else echo no; fi
  }
  waited() { said result "$1" $'## Completed (1)\n\n### dispatch-report [bash] — completed\nIntent: x\n```\n'"$2"$'\n```\n'; }
  same "a refusal that the agent waited for" "$(talked "$(said result 1 "$job"),$(waited 2 "$first$no")" told_in | jq '.worker | length')" 1
  same "a start that the agent waited for" "$(talked_start "$ask,$(said result 1 "$job"),$(waited 2 "Do it.")")" yes
  same "a start in the background" "$(talked_start "$ask,$(said result 1 "$job")")" no
  same "a start in the background with its result" "$(talked_start "$ask,$(said result 1 "$job"),$(late 2 "$ended"$'\n'"Do it.")")" yes
  same "the agent runs" "$(for each in "omp omp" " omp" "omp claude-code" "claude-code claude-code"; do disk_of "${each% *}" "${each#* }" <<<'{"pod":"p","reports":[]}'; done | jq -s -c 'map(.agent)')" '[true,false,false,true]'
  opens() { if stays_open <<<"[$1]"; then echo yes; else echo no; fi; }
  local open='{"msg":"an ended task launch stays open in Dispatch","reason":"its launcher sends 1 reports that have no answer yet"}'
  same "a launch that waits for its report" "$(opens "{},$open")" yes
  same "a launch of which nobody knows" "$(opens "$(jq -c '.reason = "it is not known if its launcher still sends a report"' <<<"$open")")" no
  local holds='{"time":"2027-01-02T00:00:00.5Z","msg":"supervise: the pod of this update round is held; the replacement waits","pod":"p","unfinishedTask":["implementer a"],"reportOwed":["implementer a","tester b"]}'
  local still; still=$(jq -c '.time = "2027-01-02T00:31:00.1Z" | del(.reportOwed)' <<<"$holds")
  same "why the pod stays" "$(held_in p 1800 <<<"[$holds,{\"msg\":\"x\",\"pod\":\"p\"}]" | jq -c .)" '{"pod":"p","grace":1800,"waited":0,"reports":["implementer a","tester b"],"tasks":["implementer a"]}'
  same "how long the pod stays" "$(held_in p 1800 <<<"[$holds,$still,$(jq -c '.pod = "q" | .time = "2027-01-03T00:00:00Z"' <<<"$still")]" | jq -c .)" '{"pod":"p","grace":1800,"waited":1860,"reports":[],"tasks":["implementer a"]}'
  same "a pod that nothing holds" "$(held_in q 1800 <<<"[$holds]")" null
  declaring() {
    local want=$1 case=$2 got wait='{"key":"w","attempt":"a","launch":1,"answer":null,"wait":{"task_wait":{"waiting_on":"x","wake_at":"2027-01-02T01:00:00Z","own_job":false}}}'
    local stored='[{"id":"w","attempt":"a","launch":1,"waiting_on":"x","wake_at":"2027-01-02T01:00:00.000Z","own_job":false,"current":true}]'
    shift 2
    put during '[{"id":"a","launches":1,"receipt":null}]'
    put woke "$(jq -n '"2027-01-02T01:00:03Z" | fromdateiso8601')"
    put later '[{"id":"a","launches":2,"receipt":"r","from":2,"status":"applied","facts":["k"]}]'
    put disk-waits-before disk-waits-during '{"pod":"p","waits":['"$wait"']}'
    put disk-waits-after '{"pod":"p","waits":['"${wait/'"answer":null'/'"answer":"{\"id\":\"w\",\"current\":true}"'}"']}'
    put disk-during '{"pod":"p","agent":false,"reports":[]}'
    put waits-during '[]'
    put waits-after "$stored"
    put matched '{"pod":2,"wait":1}'
    put daemon-gone true
    put pod-before '{"uid":"p","restarts":0,"ready":true}'
    put pod-after '{"uid":"p","restarts":1,"ready":true}'
    if [ "$case" = wait-lost-answer ]; then
      put waits-during "$stored"
      put matched '{"wait":2}'
    fi
    while [ $# -gt 0 ]; do printf '%s\n' "$2" >"$work/$1"; shift 2; done
    got=$(judge_declared "$case" "$work")
    if [ "$got" != "$want" ] && { [ -z "$want" ] || [[ $got != *"$want"* ]]; }; then
      printf 'FAIL self-test, %s: want %s, got %s\n' "$case" "${want:-nothing}" "$got" >&2
      faults=$((faults + 1))
    fi
  }
  for each in wait-lost-answer wait-killed wait-killed-daemon-down wait-killed-launcher; do
    declaring '' "$each"
    declaring "UNKNOWN the fault met no wait" "$each" matched.json '{"pod":2,"wait":0}'
    declaring "UNKNOWN the pod had no saved wait" "$each" disk-waits-before.json '{"pod":"p","waits":[]}'
    declaring "UNKNOWN the time of the saved wait" "$each" disk-waits-before.json '{"pod":"p","waits":[{"key":"w","attempt":"a","launch":1,"answer":null,"wait":null}]}'
    declaring "UNKNOWN the pod changed" "$each" disk-waits-after.json '{"pod":"q","waits":[]}'
    declaring "UNKNOWN the status of a receipt" "$each" later.json '[{"id":"a","launches":2,"receipt":"r","from":2,"status":null,"facts":["k"]}]'
    declaring "an agent started again while the wait had no answer" "$each" during.json '[{"id":"a","launches":2,"receipt":null}]'
    declaring "an agent started again before its wait was over" "$each" woke.json "$(jq -n '"2027-01-02T00:30:00Z" | fromdateiso8601')"
    declaring '' "$each" woke.json null
    declaring "the wait still has no answer" "$each" disk-waits-after.json '{"pod":"p","waits":[{"key":"w","answer":null}]}'
    declaring "Dispatch refused the wait: FORBIDDEN" "$each" disk-waits-after.json '{"pod":"p","waits":[{"key":"w","answer":"{\"code\":\"FORBIDDEN\"}"}]}'
    declaring "Dispatch has 0 waits" "$each" waits-after.json '[{"id":"w","attempt":"b","launch":1}]'
    declaring "Dispatch has 2 waits" "$each" waits-after.json '[{"id":"w","attempt":"a","launch":1},{"id":"v","attempt":"a","launch":1}]'
    declaring "Dispatch has another wait" "$each" waits-after.json '[{"id":"v","attempt":"a","launch":1}]'
    declaring "other words or another time" "$each" waits-after.json '[{"id":"w","attempt":"a","launch":1,"waiting_on":"y","wake_at":"2027-01-02T01:00:00Z","own_job":false}]'
    declaring "other words or another time" "$each" waits-after.json '[{"id":"w","attempt":"a","launch":1,"waiting_on":"x","wake_at":"2027-01-02T02:00:00Z","own_job":false}]'
    declaring "a second attempt started" "$each" later.json '[{"id":"a","launches":1,"receipt":null},{"id":"b","launches":1,"receipt":"r","from":1,"status":"applied","facts":["k"]}]'
    declaring "Dispatch has 0 reports after the wait" "$each" later.json '[{"id":"a","launches":2,"receipt":null}]'
    declaring "Dispatch has the report as returned" "$each" later.json '[{"id":"a","launches":2,"receipt":"r","from":2,"status":"returned","facts":["k"]}]'
  done
  declaring "UNKNOWN Dispatch did not take the wait" wait-lost-answer waits-during.json '[]'
  declaring "was not sent again" wait-lost-answer matched.json '{"wait":1}' disk-waits-after.json '{"pod":"p","waits":[]}'
  declaring '' wait-lost-answer disk-waits-after.json '{"pod":"p","waits":[]}'
  declaring "UNKNOWN the fault did not keep the wait" wait-killed waits-during.json '[{"id":"w","attempt":"a","launch":1}]'
  declaring "UNKNOWN the agent program did not end" wait-killed disk-during.json '{"pod":"p","agent":true,"reports":[]}'
  declaring "so nobody can send it" wait-killed disk-waits-during.json '{"pod":"p","waits":[]}'
  declaring "an agent started again while the wait had no answer" wait-killed during.json '[{"id":"a","launches":2,"receipt":null}]' disk-during.json '{"pod":"p","agent":true,"reports":[]}'
  declaring "the report is from the launch whose agent was killed" wait-killed later.json '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"applied","facts":["k"]}]'
  declaring "UNKNOWN nobody saw that the daemon was down" wait-killed-daemon-down daemon-gone.json false
  declaring "UNKNOWN the launcher did not start again" wait-killed-launcher pod-after.json '{"uid":"p","restarts":0,"ready":true}'
  waiting() {
    local want=$1 got
    shift
    put during '[{"id":"a","launches":1,"receipt":null}]'
    put later '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"applied","facts":["k"]}]'
    put disk-before disk-during '{"pod":"p","reports":[]}'
    put disk-end '{"pod":"q","reports":[]}'
    put waits-during '[{"id":"w","current":true,"ended_at":null}]'
    put held '{"pod":"p","grace":1800,"waited":1900,"reports":[],"tasks":["implementer a"]}'
    put matched '{"pod":9}'
    while [ $# -gt 0 ]; do printf '%s\n' "$2" >"$work/$1"; shift 2; done
    got=$(judge_waiting "$work")
    if [ "$got" != "$want" ] && { [ -z "$want" ] || [[ $got != *"$want"* ]]; }; then
      printf 'FAIL self-test, replaced-waiting: want %s, got %s\n' "${want:-nothing}" "$got" >&2
      faults=$((faults + 1))
    fi
  }
  waiting ''
  waiting "the pod was replaced while its agent had an unfinished task" disk-during.json '{"pod":"q","reports":[]}'
  waiting "UNKNOWN the ID of the pod is missing" disk-during.json '{"pod":null,"reports":[]}'
  waiting "UNKNOWN the ID of the pod is missing" disk-end.json null
  waiting "UNKNOWN the run met no request" matched.json '{"pod":0}'
  waiting "UNKNOWN the task had ended before" during.json '[{"id":"a","launches":1,"receipt":"r"}]'
  waiting "UNKNOWN no declared wait" waits-during.json '[]'
  waiting "UNKNOWN no declared wait" waits-during.json '[{"id":"w","current":false,"ended_at":"t"}]'
  waiting "UNKNOWN no replacement of the pod was due" held.json null
  waiting "UNKNOWN no replacement of the pod was due" held.json '{"pod":"p","grace":1800,"waited":1900,"reports":[],"tasks":["tester b"]}'
  waiting "UNKNOWN a report held the pod too" held.json '{"pod":"p","grace":1800,"waited":1900,"reports":["implementer a"],"tasks":["implementer a"]}'
  waiting "UNKNOWN the replacement was due for 60 seconds" held.json '{"pod":"p","grace":1800,"waited":60,"reports":[],"tasks":["implementer a"]}'
  waiting "an agent started again while it waited" during.json '[{"id":"a","launches":2,"receipt":null}]'
  waiting "an agent started again before its task had ended" later.json '[{"id":"a","launches":2,"receipt":"r","from":2,"status":"applied","facts":["k"]}]'
  waiting "Dispatch has 0 reports" later.json '[{"id":"a","launches":1,"receipt":null}]'
  waiting "Dispatch has the report as returned" later.json '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"returned","facts":["k"]}]'
  waiting "the pod was not replaced after the task had ended" disk-end.json '{"pod":"p","reports":[]}'
  same "a second message that the judge saw" "$(judge_planted told-twice 'the architect got 2 messages about the report, want one')" ''
  same "a second message and another fault" "$(judge_planted told-twice $'the architect got 2 messages about the report, want one\nEnvoy took no message to the architect')" 'Envoy took no message to the architect'
  same "a planted new pod" "$(judge_planted end-pod $'the pod was replaced while its report had no answer\nan agent started again')" ''
  same "a planted new pod that the judge did not see" "$(judge_planted end-pod 'an agent started again')" 'the judge did not see the planted fault, and said: an agent started again'
  # lost CASE WANTED-WORDS [FILE CONTENT]...: as expect, for the judge of a lost disk.
  local saved1='{"key":"k","attempt":"a","launch":1,"facts":["s","","c1",3],"answer":null}'
  local anew='[{"id":"a","launches":2,"receipt":"r","from":2,"status":"applied","facts":["s","","c2",3]}]'
  lost() {
    local said of=$1 want=$2
    put during "$unsent"
    put later "$anew"
    put between "[{\"work\":$unsent,\"agents\":0}]"
    put disk-during '{"pod":"p","agent":true,"reports":['"$saved1"']}'
    put pod-before '{"name":"p","uid":"u1"}'
    put pod-after '{"name":"p","uid":"u2"}'
    put matched '{"pod":2,"report":1}'
    put branch '{"pull":3,"head":"c1","commit":"c2","status":"ahead"}'
    put disk-end '{"pod":"q","reports":[]}'
    case $of in
      lost-disk-counted)
        put during later "$counts"
        put between "[{\"work\":$counts,\"agents\":0}]"
        put branch null
        ;;
      lost-disk) put between '[]' ;;
      lost-disk-unread) put matched '{"pod":2,"report":1,"read":3}' ;;
    esac
    shift 2
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/$1"
      shift 2
    done
    said=$(judge_lost "$of" "$work")
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$of" "$want" "$said" >&2
      faults=1
    fi
  }
  for each in lost-disk-counted lost-disk lost-disk-unread; do
    lost "$each" ""
    lost "$each" "" pod-after.json null
    lost "$each" "UNKNOWN the fault met no request" matched.json '{"pod":2,"report":0}'
    lost "$each" "UNKNOWN the pod was not lost" pod-after.json '{"name":"p","uid":"u1"}'
    lost "$each" "UNKNOWN the pod before the loss" pod-before.json null
  done
  lost lost-disk-counted "an agent started again after the pod was lost" later.json "${counts/'"launches":1'/'"launches":2'}"
  lost lost-disk-counted "an agent started again after the pod was lost" between.json "[{\"work\":${counts/'"launches":1'/'"launches":2'},\"agents\":1}]"
  lost lost-disk-counted "an agent started again after the pod was lost" later.json "${counts%]},$another]"
  lost lost-disk-counted "Dispatch has 2 reports" later.json "${counts%]},${counts#[}"
  lost lost-disk-counted "the receipt changed" later.json "${counts/'"r"'/'"s"'}"
  lost lost-disk-counted "as historical" later.json "${counts/applied/historical}"
  lost lost-disk-counted "UNKNOWN Dispatch had no report before" during.json "$unsent"
  lost lost-disk-counted "UNKNOWN nobody watched" between.json '[]'
  lost lost-disk "Dispatch has 0 reports" later.json '[{"id":"a","launches":2,"receipt":null}]'
  lost lost-disk "not from the agent that started after the loss" later.json "${anew/'"from":2'/'"from":1'}"
  lost lost-disk "2 agents started after the pod was lost" later.json "${anew/'"launches":2'/'"launches":3'}"
  lost lost-disk "0 agents started after the pod was lost" later.json "${anew/'"launches":2'/'"launches":1'}"
  lost lost-disk "a second attempt" later.json "${anew%]},$another]"
  lost lost-disk "the pull request 4, not 3" later.json "${anew/'"c2",3'/'"c2",4'}"
  lost lost-disk "does not continue from the last pushed one (GitHub: diverged)" branch.json '{"pull":3,"head":"c1","commit":"c2","status":"diverged"}'
  lost lost-disk "does not continue from the last pushed one (GitHub: behind)" branch.json '{"pull":3,"head":"c1","commit":"c2","status":"behind"}'
  lost lost-disk "" branch.json '{"pull":3,"head":"c1","commit":"c1","status":"identical"}'
  lost lost-disk "as accepted-late" later.json "${anew/applied/accepted-late}"
  lost lost-disk "UNKNOWN the fault did not keep" during.json "$counts"
  lost lost-disk "UNKNOWN the lost disk had no saved report" disk-during.json '{"pod":"p","reports":[]}'
  lost lost-disk "UNKNOWN the lost disk had no saved report" disk-during.json '{"pod":"p","reports":['"${saved1/'"answer":null'/'"answer":"{}"'}"']}'
  lost lost-disk "UNKNOWN the pull request of the saved report" branch.json '{"pull":3}'
  lost lost-disk "UNKNOWN the pull request of the saved report" disk-during.json '{"pod":"p","reports":['"${saved1/',3]'/']'}"']}'
  lost lost-disk "UNKNOWN nobody compared" branch.json '{"pull":3,"head":"c1"}'
  lost lost-disk "UNKNOWN the saved report is on the disk of the new pod" disk-end.json '{"pod":"q","reports":['"${saved1/'"answer":null'/'"answer":"{}"'}"']}'
  lost lost-disk "" disk-end.json '{"pod":"q","reports":[{"key":"m","attempt":"a","launch":2,"facts":["s","","c2",3],"answer":"{}"}]}'
  for each in lost-disk lost-disk-unread; do
    lost "$each" "UNKNOWN the disk of the pod after the loss cannot be read" disk-end.json null
    lost "$each" "UNKNOWN the disk of the pod after the loss cannot be read" disk-end.json '{"pod":"q"}'
    lost "$each" "UNKNOWN the disk of the pod after the loss cannot be read" disk-end.json '{"reports":[]}'
  done
  lost lost-disk-counted "" disk-end.json null
  lost lost-disk "Dispatch has 0 reports" branch.json '{"pull":3,"head":"c1"}' later.json '[{"id":"a","launches":2,"receipt":null}]'
  lost lost-disk "UNKNOWN the status, the launch" later.json "$(jq -c 'del(.[0].from)' <<<"$anew")"
  lost lost-disk-unread "an agent started while Dispatch could not be read" between.json "[{\"work\":$unsent,\"agents\":0},{\"work\":${unsent/'"launches":1'/'"launches":2'},\"agents\":0}]"
  lost lost-disk-unread "an agent started while Dispatch could not be read" between.json "[{\"work\":$unsent,\"agents\":1}]"
  lost lost-disk-unread "" between.json "[{\"work\":$unsent,\"agents\":null},{\"work\":$unsent,\"agents\":0}]"
  lost lost-disk-unread "UNKNOWN nobody read the agents" between.json "[{\"work\":$unsent,\"agents\":null}]"
  lost lost-disk-unread "UNKNOWN the fault met no request" matched.json '{"pod":2,"report":1,"read":0}'
  lost lost-disk-unread "2 agents started after the pod was lost" later.json "${anew/'"launches":2'/'"launches":3'}"
  # late CASE WANTED-WORDS [FILE CONTENT]...: as expect, for the judge of a report with no final answer. The report is
  # saved at 00:00:00Z, the message comes 31 minutes later, the daemon is read at 35 minutes and after its restart.
  local zero=1798761600 saved2='{"key":"k","attempt":"a","launch":1,"saved_at":"2027-01-01T00:00:00.123Z","facts":["k"],"answer":null}'
  local notice="The report for the attempt a of T-1, launch 1, that the implementer of T-1 saved at 2027-01-01T00:00:00Z has no final answer yet. The last try: dial tcp: connection refused"
  local printed='{"key":"k","saved":true,"sent":false}'$'\n''dispatch report: connect ECONNREFUSED; the report is saved'
  # message AT KEY [STATUS] [REASON] [ROLE]: one message that the daemon sent to an agent, AT seconds after the save.
  message() { jq -cn --argjson at "$((zero + $1))" --arg key "$2" --arg reason "${4:-$notice}" --argjson status "${3:-200}" --arg role "${5:-architect}" '{$at, to: "notifications.role.legion-p-t-1-\($role)", $key, text: "message-refused on T-1", payload: {$reason}, $status}'; }
  # published AT MESSAGE...: what the daemon sent, read AT seconds after the save.
  published() { jq -cn --argjson at "$((zero + $1))" '{$at, published: $ARGS.positional | map(fromjson)}' --args "${@:2}"; }
  late() {
    local said of=$1 want=$2
    put during "$unsent"
    put later "$counts"
    [ "$of" = no-answer ] || put later "$unsent"
    put disk-during '{"pod":"p","agent":true,"reports":['"$saved2"']}'
    put published-before "$(published 2100 "$(message 1860 unanswered/k)")"
    put published-after "$(published 2460 "$(message 1860 unanswered/k)" "$(message 2200 unanswered/k)")"
    put printed "$(jq -cn --arg text "$printed" '[$text]')"
    put matched '{"pod":3,"report":1}'
    shift 2
    while [ $# -gt 0 ]; do
      printf '%s' "$2" >"$work/$1"
      shift 2
    done
    said=$(judge_late "$of" "$work")
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$of" "$want" "$said" >&2
      faults=1
    fi
  }
  for each in no-answer no-answer-pull; do
    late "$each" ""
    late "$each" "" published-after.json "$(published 2460 "$(message 1860 unanswered/k)")"
    late "$each" "the architect heard nothing of the report in 35 minutes" published-before.json "$(published 2100)" published-after.json "$(published 2460)"
    late "$each" "the architect heard nothing" published-before.json "$(published 2100 "$(message 1860 other "" "T-1 waits")")"
    late "$each" "the architect heard nothing" published-before.json "$(published 2100 "$(message 1860 unanswered/k 200 "" implementer)")"
    late "$each" "" published-before.json "$(published 2100 "$(message 1860 unanswered/k 404)" "$(message 1870 unanswered/k:r1)")" \
      published-after.json "$(published 2460 "$(message 1860 unanswered/k 404)" "$(message 1870 unanswered/k:r1)")"
    late "$each" "the architect got 2 messages" published-before.json "$(published 2100 "$(message 1860 unanswered/k)" "$(message 1870 unanswered/k:r1)")"
    late "$each" "the architect got 2 messages" published-before.json "$(published 2100 "$(message 1860 unanswered/k)" "$(message 1900 unanswered/l)")"
    late "$each" "before 30 minutes after the save" published-before.json "$(published 2100 "$(message 900 unanswered/k)")"
    late "$each" "" published-before.json "$(published 2100 "$(message 1790 unanswered/k)")"
    late "$each" "does not give the last error" published-before.json "$(published 2100 "$(message 1860 unanswered/k 200 "${notice% The last try:*} The last try: ")")"
    late "$each" "Envoy took no message" published-before.json "$(published 2100 "$(message 1860 unanswered/k 500)")"
    late "$each" "Envoy took no message" published-before.json "$(published 2100 "$(message 1860 unanswered/k null)")"
    late "$each" "" published-before.json "$(published 2100 "$(message 1860 unanswered/k 500)" "$(message 1870 unanswered/k)")"
    late "$each" "a second message about the report came after the daemon restarted" published-after.json "$(published 2460 "$(message 1860 unanswered/k)" "$(message 2200 unanswered/k2)")"
    late "$each" "did not print the error" printed.json '[]'
    late "$each" "" printed.json "$(jq -cn --arg text "08:54:26 rc=0 $printed" '[$text]')"
    late "$each" "did not print the error" printed.json "$(jq -cn --arg text "${printed/'"k"'/'"l"'}" '[$text]')"
    late "$each" "did not print the error" printed.json "$(jq -cn --arg text '{"key":"k","saved":true,"sent":true,"status":400}'$'\n''dispatch report: refused (400): REPORT_INVALID' '[$text]')"
    late "$each" "" printed.json "$(jq -cn --arg text "$printed" '["other", $text]')"
    late "$each" "UNKNOWN the fault met no request" matched.json '{"pod":3,"report":0}'
    late "$each" "UNKNOWN the pod had no saved report" disk-during.json '{"pod":"p","reports":[]}'
    late "$each" "UNKNOWN the time of the save is missing" disk-during.json '{"pod":"p","reports":['"${saved2/'"saved_at":"2027-01-01T00:00:00.123Z",'/}"']}'
    late "$each" "UNKNOWN nobody read what the daemon sent" published-after.json null
    late "$each" "UNKNOWN nobody read what the daemon sent" published-before.json '{"published":[]}'
    late "$each" "UNKNOWN the daemon was read before 30 minutes" published-before.json "$(published 1700 "$(message 1600 unanswered/k)")"
    late "$each" "UNKNOWN nobody read what the command printed" printed.json null
    late "$each" "UNKNOWN Dispatch had the report before the daemon restarted" during.json "$counts"
  done
  late no-answer "Dispatch has 0 reports after the fault" later.json "$unsent"
  late no-answer "Dispatch has 2 reports" later.json "${counts%]},${counts#[}"
  late no-answer "as historical" later.json "${counts/applied/historical}"
  late no-answer "the receipt is from launch 2" later.json "${counts/'"from":1'/'"from":2'}"
  late no-answer "Dispatch has other facts" later.json "${counts/'"facts":["k"]'/'"facts":["other"]'}"
  late no-answer "UNKNOWN the status, the launch" later.json "$(jq -c 'del(.[0].from)' <<<"$counts")"
  late no-answer-pull "Dispatch took the report with a pull request that does not exist" later.json "$counts"
  late no-answer-pull "" later.json "${counts/'"facts":["k"]'/'"facts":["own"]'}"
  ended() {
    local want=$1 got
    shift
    put during '[{"id":"a","launches":1,"receipt":null}]'
    put later '[{"id":"a","launches":2,"receipt":"r2","from":2,"status":"applied","facts":["other words","","c",3]}]'
    put disk-during '{"pod":"p","reports":[{"key":"k","attempt":"a","launch":1,"facts":["s","","c",3],"answer":null}]}'
    put seen '[{"key":"k","answer":null},{"key":"k","answer":"{\"id\":\"r1\",\"status\":\"historical\"}"}]'
    put starts '[{"text":"Do it.","refused":null},{"text":"An earlier start of this work saved a report that does not count. It is in the file `/s/saved/k.json`; x","refused":null}]'
    put pod-before pod-after '{"uid":"p"}'
    put matched '{"pod":2,"report":1,"daemon":1}'
    while [ $# -gt 0 ]; do printf '%s\n' "$2" >"$work/$1"; shift 2; done
    got=$(judge_ended "$work")
    if [ "$got" != "$want" ] && { [ -z "$want" ] || [[ $got != *"$want"* ]]; }; then
      printf 'FAIL self-test, late-report: want %s, got %s\n' "${want:-nothing}" "$got" >&2
      faults=$((faults + 1))
    fi
  }
  local next='[{"id":"a","launches":2,"receipt":"r2","from":2,"status":"applied","facts":["w","","c",3]}]'
  ended ''
  ended "UNKNOWN the fault met no request" matched.json '{"pod":2,"report":1,"daemon":0}'
  ended "UNKNOWN no saved report waited" disk-during.json '{"pod":"p","reports":[]}'
  ended "UNKNOWN the fault did not keep" during.json '[{"id":"a","launches":1,"receipt":"r1"}]'
  ended "UNKNOWN the pod changed" pod-after.json '{"uid":"q"}'
  ended "UNKNOWN the pod changed" pod-after.json null
  ended "the late report has no answer" seen.json '[{"key":"k","answer":null}]'
  ended "UNKNOWN nobody read how" starts.json '[]'
  ended "UNKNOWN nobody read how" starts.json null
  ended "UNKNOWN the commit or the pull request" disk-during.json '{"pod":"p","reports":[{"key":"k","attempt":"a","launch":1,"facts":["s","","",""],"answer":null}]}'
  ended "Dispatch has the late report as applied" seen.json '[{"key":"k","answer":"{\"status\":\"applied\"}"}]'
  ended "a second attempt started" later.json "${next%]},{\"id\":\"b\",\"launches\":1,\"receipt\":null}]"
  ended "0 agents started after" later.json '[{"id":"a","launches":1,"receipt":null}]'
  ended "2 agents started after" later.json "${next/'"launches":2'/'"launches":3'}"
  ended "the next agent did not get the file" starts.json '[{"text":"Do it.","refused":null},{"text":"Do it.","refused":null}]'
  ended "the next agent did not get the file" starts.json '[{"text":"An earlier start of this work saved a report that does not count. It is in the file `/s/saved/l.json`","refused":null}]'
  ended "Dispatch has 0 reports" later.json '[{"id":"a","launches":2,"receipt":null}]'
  ended "the next agent as returned" later.json "${next/applied/returned}"
  ended "the report is from launch 1" later.json "${next/'"from":2'/'"from":1'}"
  ended "did the work again: its report names [\"d\",3]" later.json "${next/'"c"'/'"d"'}"
  ended "did the work again: its report names [\"c\",4]" later.json "${next/,3]/,4]}"
  sent() { jq -cn --argjson all "[$(IFS=,; echo "$*")]" '$all'; }
  way() { jq -cn --argjson more "$1" '{kind: "report", key: "k", attempt: "a", launch: 1, run: "r", from: "p", own: true} + $more'; }
  senders() { same "who sent: $1" "$(printf '%s\n' "$2" >"$work/sent.json"; judge_senders "$work")" "$3"; }
  senders "the run that saved it" "$(sent "$(way '{}')" "$(way '{}')" "$(way '{"kind":"wait","key":"w"}')")" ''
  senders "each run its own" "$(sent "$(way '{}')" "$(way '{"key":"l","launch":2,"run":"s"}')" "$(way '{"key":"m","attempt":"b"}')")" ''
  senders "the daemon too" "$(sent "$(way '{}')" "$(way '{"from":"d","own":false,"run":null}')")" 'd sent a report or a wait, and it is no pod of the issue'
  senders "a wait of no task" "$(sent "$(way '{}')" "$(way '{"kind":"wait","key":"w","attempt":null,"launch":null,"run":"s"}')")" ''
  senders "the daemon a wait of no task" "$(sent "$(way '{}')" "$(way '{"kind":"wait","key":"w","attempt":null,"launch":null,"from":"d","own":false}')")" 'd sent a report or a wait, and it is no pod of the issue'
  senders "the daemon a wait" "$(sent "$(way '{}')" "$(way '{"kind":"wait","key":"w","from":"d","own":false}')")" 'd sent a report or a wait, and it is no pod of the issue'
  senders "the next run too" "$(sent "$(way '{}')" "$(way '{"run":"s"}')")" 'two runs of the agent sent the report k'
  senders "the next run alone" "$(sent "$(way '{"run":"s"}')" "$(way '{"key":"l","launch":2,"run":"s"}')")" 'one run of the agent sent what two launches of a saved'
  for each in null '[]' "$(sent "$(way '{"kind":"wait"}')")"; do senders "no report" "$each" 'UNKNOWN nobody saw a report on its way to Dispatch'; done
  for each in from launch attempt run; do
    senders "no $each" "$(sent "$(way "{\"$each\":null}")")" 'UNKNOWN the sender, the launch or the login of a request with a report or a wait is missing'
    senders "a wait with no $each" "$(sent "$(way '{}')" "$(way "{\"kind\":\"wait\",\"key\":\"w\",\"$each\":null}")")" 'UNKNOWN the sender, the launch or the login of a request with a report or a wait is missing'
  done
  same "a fault beside what is missing" "$(worst $'UNKNOWN the pod changed\na report is late')" 'a report is late'
  same "only what is missing" "$(worst 'UNKNOWN the pod changed')" 'UNKNOWN the pod changed'
  same "a planted sender" "$(judge_planted daemon-sends 'd sent a report or a wait, and it is no pod of the issue')" ''
  same "a planted run" "$(judge_planted next-run-sends $'two runs of the agent sent the report k\none run of the agent sent what two launches of a saved')" ''
  same "a planted sender and another fault" "$(judge_planted daemon-sends $'d sent a report or a wait, and it is no pod of the issue\nDispatch has 2 reports')" 'Dispatch has 2 reports'
  same "a planted fault that the judge saw" "$(judge_planted unsaved $'an agent started again\na saved report left the disk, so nobody can send it')" ''
  same "a planted fault that the judge did not see" "$(judge_planted unsaved '')" 'the judge did not see the planted fault, and said: nothing'
  same "another fault than the planted one" "$(judge_planted unsaved 'Dispatch has 2 reports')" 'the judge did not see the planted fault, and said: Dispatch has 2 reports'
  same "a control that showed nothing" "$(judge_planted unsaved 'UNKNOWN the pod changed')" 'UNKNOWN the pod changed'
  same "a planted sender in a run that showed nothing" "$(judge_planted daemon-sends $'UNKNOWN the agent lives\nd sent a report or a wait, and it is no pod of the issue')" 'UNKNOWN the agent lives'
  good killed
  put disk-waits-before waits-after null
  same "a lost report that Dispatch has" "$(arrived "$work" && echo yes)" yes
  put later '[{"id":"a","launches":2,"receipt":"r","from":2}]'
  same "a lost report that Dispatch does not have" "$(arrived "$work" || echo no)" no
  put disk-waits-before '{"pod":"p","waits":[{"key":"w"}]}'
  put waits-after '[{"id":"w"}]'
  same "a lost wait that Dispatch has" "$(arrived "$work" && echo yes)" yes
  put waits-after '[{"id":"v"}]'
  same "a lost wait that Dispatch does not have" "$(arrived "$work" || echo no)" no
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' planted='' ended='' due='' declares='' spec='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --control) planted=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
control='' lost='' late='' hold=900
case $case in
  through | other) control=yes ;;
  lost-answer) hold=120 ;;
  killed | refused) ;;
  replaced) due=yes ;;
  replaced-waiting) due=alone ;;
  killed-daemon-down | killed-launcher) hold=300 ;;
  late-report) ended=yes hold=1200 ;;
  wait-lost-answer) declares=yes hold=120 ;;
  wait-killed | wait-killed-daemon-down | wait-killed-launcher) declares=yes hold=300 ;;
  lost-disk-counted | lost-disk | lost-disk-unread) lost=yes hold=600 ;;
  no-answer | no-answer-pull) late=yes hold=2100 ;;
  *) unknown "case '$case'" ;;
esac
case "$case $planted" in
  *' ') ;;
  'killed unsaved' | 'killed daemon-sends' | 'wait-killed unsaved') hold=120 ;;
  'late-report next-run-sends' | 'no-answer told-twice' | 'replaced end-pod' | 'replaced-waiting end-pod') ;;
  *) unknown "control '$planted' of the case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
case $program in
  claude-code | omp) ;;
  *) unknown "only the conversations of claude-code and omp can be read, not those of $program" ;;
esac
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
hold=${AGENT_REPORT_HOLD:-$hold}

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

work_now() {
  staging read "$issue" work >"$dir/workflow.json" || return 1
  agents=$(agents_in "$dir/workflow.json")
  work_of "$dir/workflow.json" >"$1"
}
on() {
  faulty=yes
  local order orders=() report="^PUT /api/v2/issues/$issue/runs/[^/?]+/reports([?]|\$)"
  [ -z "$declares" ] || report="^PUT /api/v2/issues/$issue/workflow/waits/[^/?]+([?]|\$)"
  case $case in
    replaced-waiting) rules=pod orders=('count --from pod') ;;
    through | other) rules='pod daemon report' orders=('count --from pod' 'count --from daemon' 'count --match') ;;
    lost-answer) rules=report orders=('lose-answer --match') ;;
    wait-lost-answer) rules=wait orders=('lose-answer --match') ;;
    wait-killed*) rules='pod wait' orders=('refuse --from pod' 'refuse --match') ;;
    no-answer-pull) rules='pod report' orders=('count --from pod' 'count --match') ;;
    lost-disk-counted) rules='pod report' orders=('count --from pod' 'count --match') ;;
    # The fault on the daemon's reads starts just before the pod is lost, as the third.
    lost-disk-unread) rules='pod report read' orders=('refuse --from pod' 'refuse --match') ;;
    *) rules='pod report' orders=('refuse --from pod' 'refuse --match') ;;
  esac
  for order in "${orders[@]}"; do
    read -ra order <<<"$order"
    [ "${order[-1]}" != --match ] || order+=("$report")
    staging on "$issue" dispatch "${order[@]}" || unknown "the fault did not start"
  done
  [ "$case" != other ] || staging on "$issue" dispatch refuse --instead NOBODY-1 || unknown "the fault did not start"
}
works() { work_now "$dir/before.json" && [ -n "$agents" ]; }
# look NAME: reads the pod's disk. A report leaves it when nobody needs it any more, so seen.json keeps each one. After
# an update round the issue has no pod until its next agent starts, and the pod is then called none.
look() {
  local saved running
  saved=$(staging read "$issue" saved | saved_of "$dir/workflow.json") && running=$(program_now) || return 1
  if [ -n "$due" ]; then saved=$(jq '.pod //= "none"' <<<"$saved"); fi
  disk_of "$running" "$program" <<<"$saved" >"$dir/disk-$1.json" && jq -s '[.[0][]?, .[1].reports[]] | unique' \
    "$dir/seen.json" "$dir/disk-$1.json" >"$dir/seen-now.json" && mv "$dir/seen-now.json" "$dir/seen.json"
}
saved() { look before && jq -e 'any(.reports[]; .answer == null)' "$dir/disk-before.json" >/dev/null; }
waits_for_report() { staging read "$issue" log | stays_open; }
launch_ended() {
  work_now "$dir/during.json" &&
    jq -e '[.attempts[] | select(.definition.role == "implementer") | .launches[]] | .[0].retired == true' "$dir/workflow.json" >/dev/null
}
started() { look last && talk | task_starts >"$dir/starts.json" && jq -e 'map(select(.text != null and .refused == null)) | length > 1' "$dir/starts.json" >/dev/null; }
next_counted() { look after && counted; }
counted() { work_now "$dir/after.json" && jq -e 'any(.[]; .receipt != null)' "$dir/after.json" >/dev/null; }
answered() { look after && jq -e 'all(.reports[]; .answer != null)' "$dir/disk-after.json" >/dev/null; }
looked() { look last && { [ "$case" != refused ] || { talk | told_in >"$dir/told.json" && staging read "$issue" comments architect >"$dir/heard.json"; }; }; }
knows_ask() { talk | read_ask "$spec"; }
heard() { looked && work_now "$dir/later.json" && [[ $(judge "$case" "$dir" && judge_heard "$dir") != *" was told "* ]]; }
moved() { look end && jq -e --slurpfile before "$dir/disk-before.json" '(.pod | type == "string" and . != $before[0].pod) and (.reports | type) == "array"' "$dir/disk-end.json" >/dev/null; }
# gone: the pod of the issue was deleted, or another one stands in its place.
gone() {
  staging read "$issue" pod >"$dir/pod-after.json" &&
    jq -e --slurpfile old "$dir/pod-before.json" '. == null or .uid != $old[0].uid' "$dir/pod-after.json" >/dev/null
}
held_now() { staging read "$issue" log | held_in "$(jq -r .pod "$dir/disk-before.json")" "$grace" >"$dir/held.json"; }
due_for() { held_now && jq -e --arg of "$1" 'any(.[$of][]?; startswith("implementer "))' "$dir/held.json" >/dev/null; }
due_or_moved() { elsewhere || due_for "$1"; }
outlasted() { held_now && jq -e '.waited >= .grace' "$dir/held.json" >/dev/null; }
ordered() { staging "do" "$issue" replace-pod >"$dir/order.json"; }
# stays: orders the replacement of the pod, and waits until it has been due longer than pod_update_grace_minutes, or the pod is gone.
stays() {
  if [ "$planted" = end-pod ]; then
    staging "do" "$issue" end-pod >/dev/null || unknown "the pod was not deleted"
    within 900 "the pod is gone" elsewhere || unknown "the pod is still there"
    return
  fi
  grace=$(staging read "$issue" setting | jq -er '(.pod_update_grace_minutes // 30) * 60 | floor') || unknown "nobody can read pod_update_grace_minutes"
  within 300 "the daemon is to replace the pod" ordered || unknown "the daemon did not take the order to replace the pod"
  within 600 "the replacement waits for the agent, or the pod is gone" due_or_moved "$1" || unknown "no replacement of the pod was due"
  if elsewhere; then return; fi
  sleep "$grace"
  within 600 "the pod has stayed longer than pod_update_grace_minutes" outlasted || true
}
elsewhere() { look during && jq -e --slurpfile before "$dir/disk-before.json" '.pod | type == "string" and . != $before[0].pod' "$dir/disk-during.json" >/dev/null; }
waits_of() { work_now "$dir/now.json" && declared_in "$dir/now.json" <"$dir/workflow.json" >"$dir/waits-$1.json"; }
disk_waits() { staging read "$issue" saved | saved_of "$dir/workflow.json" | own_waits_of "$dir/workflow.json" >"$dir/disk-waits-$1.json"; }
wait_saved() { disk_waits before && jq -e '.waits != []' "$dir/disk-waits-before.json" >/dev/null; }
wait_answered() {
  disk_waits after && waits_of after &&
    jq -e --slurpfile before "$dir/disk-waits-before.json" '[.waits[] | select(.key == $before[0].waits[0].key)] | all(.[]; .answer != null)' \
      "$dir/disk-waits-after.json" >/dev/null
}
# after_wait: Dispatch has the report. woke.json gets the time at which another start of the agent was first seen.
after_wait() {
  local status=0
  next_counted || status=1
  if [ "$(<"$dir/woke.json")" = null ] && jq -e --slurpfile before "$dir/disk-waits-before.json" \
    '$before[0].waits[0] as $saved | any(.[]?; .id == $saved.attempt and .launches > $saved.launch)' "$dir/after.json" >/dev/null; then
    jq -n 'now' >"$dir/woke.json"
  fi
  return "$status"
}
declared() { waits_of before && look before && jq -e 'any(.[]; .current)' "$dir/waits-before.json" >/dev/null; }
daemon_gone() {
  if staging read "$issue" daemon >/dev/null 2>"$dir/daemon.txt"; then
    echo false
  elif grep -qF 'the project has no daemon now' "$dir/daemon.txt"; then
    echo true
  else
    echo null
  fi
}
start_daemon() {
  daemon_gone >"$dir/daemon-gone.json"
  staging "do" "$issue" daemon start >/dev/null || unknown "the daemon did not start"
  stopped=''
}
github() { gh api --hostname github.com "$@"; }
# published NAME: what the daemon sent about the issue, and the time of the reading.
published() { staging read "$issue" published | jq --argjson at "$(date +%s)" '{$at, published: .}' >"$dir/published-$1.json"; }
printed() { talk | printed_in >"$dir/printed.json"; }
# watch SECONDS: reads Dispatch and the number of the task's agents in the pod every 10 seconds, into between.json. A
# reading of the agents that failed is null.
watch() {
  local until=$((SECONDS + $1)) running
  : >"$dir/between.jsonl"
  while [ "$SECONDS" -lt "$until" ]; do
    work_now "$dir/now.json" || return 1
    running=$(staging read "$issue" agents | at_work "$agents") || running=null
    jq -c --argjson agents "$running" '{work: ., $agents}' "$dir/now.json" >>"$dir/between.jsonl"
    sleep 10
  done
  jq -s . "$dir/between.jsonl" >"$dir/between.json"
  printf '   %s no more watching\n' "$(date -u +%FT%TZ)"
}

read_program='' agents='' rules='' repo='' pushed=''
begin_run "agent-report-$program-$case${planted:+-$planted}"
if [ -n "$lost" ]; then repo=$(jq -er .target.repo "$dir/manifest.json") || unknown "the run names no repository"; fi
within 3600 "Dispatch has the start of an implementer" works || unknown "no implementer started"
# A control has no fault for this issue, so it counts from here. A fault comes after the agent has read its task, which it
# reads from Dispatch.
[ -z "$control" ] || on
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
within 900 "the implementer has its task" began || unknown "the implementer did not get its task"
if [ "$case" = refused ]; then within 900 "the implementer has read the ask block" knows_ask || unknown "the implementer did not read the ask block of the issue"; fi
[ -n "$faulty" ] || on
for file in during after disk-before disk-during disk-after disk-end seen held told waits-during waits-after disk-waits-before disk-waits-during disk-waits-after woke starts daemon-gone pod-before pod-after between branch \
  published-before published-after printed; do
  printf null >"$dir/$file.json"
done
if [ -n "$control" ]; then
  within 3600 "Dispatch has the report" counted || true
  sleep 120
elif [ -n "$lost" ]; then
  if [ "$case" = lost-disk-counted ]; then
    within 3600 "Dispatch has the report" counted || unknown "Dispatch has no report of the agent"
  else
    within 3600 "a report is saved and has no answer" saved || unknown "the agent saved no report during the fault"
  fi
  work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
  look during || unknown "the pod's disk cannot be read"
  staging read "$issue" pod >"$dir/pod-before.json" || unknown "the pod cannot be read"
  if [ "$case" != lost-disk-counted ]; then
    pull=$(jq -er --slurpfile d "$dir/during.json" \
      '[.reports[] | select(.answer == null and (.attempt | IN($d[0][].id)))][0].facts[3] | numbers' "$dir/disk-during.json") ||
      unknown "the saved report names no pull request"
    pushed=$(github "repos/$repo/pulls/$pull" --jq .head.sha) || unknown "the pull request $pull cannot be read"
    jq -n --argjson pull "$pull" --arg head "$pushed" '{$pull, $head}' >"$dir/branch.json"
  fi
  if [ "$case" = lost-disk-unread ]; then
    staging on "$issue" dispatch refuse --from daemon --match '^GET ' || unknown "the fault did not start"
  fi
  staging "do" "$issue" lose-pod >/dev/null || unknown "the pod was not deleted"
  within 300 "the pod is lost" gone || unknown "the pod is still there"
  if [ "$case" != lost-disk ]; then watch "$hold" || unknown "Dispatch cannot be read after the loss"; fi
elif [ -n "$late" ]; then
  within 3600 "a report is saved and has no answer" saved || unknown "the agent saved no report without an answer"
  sleep "$hold"
  work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
  look during || unknown "the pod's disk cannot be read"
  if [ "$planted" = told-twice ]; then
    staging "do" "$issue" copy-notice "has no final answer yet" >/dev/null || unknown "the daemon's pod sent no copy of the message to the architect"
  fi
  published before || unknown "nobody can read what the daemon sent"
  staging "do" "$issue" daemon restart >/dev/null || unknown "the daemon did not restart"
  sleep 300
  published after || unknown "nobody can read what the daemon sent after its restart"
  printed || unknown "nobody can read what the command printed"
elif [ -n "$declares" ]; then
  within 3600 "a declared wait is saved" wait_saved || unknown "the agent saved no wait during the fault"
  if [ "$case" = wait-killed-daemon-down ]; then
    stopped=yes
    staging "do" "$issue" daemon stop >/dev/null || unknown "the daemon did not stop"
  fi
  if [[ $case = wait-killed* ]]; then staging "do" "$issue" kill agent >/dev/null || unknown "the agent program was not ended"; fi
  if [ "$planted" = unsaved ]; then staging "do" "$issue" lose-saved >/dev/null || unknown "the saved wait was not lost"; fi
  if [ "$case" = wait-killed-launcher ]; then
    staging read "$issue" pod >"$dir/pod-before.json" || unknown "the pod cannot be read"
    staging "do" "$issue" kill launcher >/dev/null || unknown "the launcher was not ended"
  fi
  sleep "$hold"
  work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
  waits_of during || unknown "Dispatch cannot be read from here"
  disk_waits during || unknown "the pod's disk cannot be read"
  look during || unknown "the pod's disk cannot be read"
  if [ "$case" = wait-killed-launcher ]; then staging read "$issue" pod >"$dir/pod-after.json" || unknown "the pod cannot be read"; fi
elif [ "$due" = alone ]; then
  within 3600 "the agent waits in the middle of its task" declared || unknown "the agent declared no wait that Dispatch has"
  stays tasks
  work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
  waits_of during || unknown "Dispatch cannot be read from here"
  look during || unknown "the pod's disk cannot be read"
elif [ -n "$ended" ]; then
  within 3600 "a report is saved and has no answer" saved || unknown "the agent saved no report during the fault"
  staging read "$issue" pod >"$dir/pod-before.json" || unknown "the pod cannot be read"
  staging "do" "$issue" kill agent >/dev/null || unknown "the agent program was not ended"
  staging "do" "$issue" kill launcher >/dev/null || unknown "the launcher was not ended"
  within 900 "the daemon holds the launch open for its report" waits_for_report || unknown "the daemon does not say that the launch waits for its report"
  staging on "$issue" daemon refuse || unknown "the fault did not start"
  rules+=' daemon'
  within "$hold" "the launch has ended in Dispatch" launch_ended || unknown "the launch did not end while its report waited"
  look during || unknown "the pod's disk cannot be read"
else
  within 3600 "a report is saved and has no answer" saved || unknown "the agent saved no report during the fault"
  if [ "$case" = killed-daemon-down ]; then
    stopped=yes
    staging "do" "$issue" daemon stop >/dev/null || unknown "the daemon did not stop"
  fi
  if [[ $case = killed* ]]; then staging "do" "$issue" kill agent >/dev/null || unknown "the agent program was not ended"; fi
  case $planted in
    unsaved) staging "do" "$issue" lose-saved >/dev/null || unknown "the saved report was not lost" ;;
    daemon-sends) staging "do" "$issue" copy-saved daemon >/dev/null || unknown "the daemon's pod sent no copy of the report" ;;
  esac
  if [ "$case" = killed-launcher ]; then
    staging read "$issue" pod >"$dir/pod-before.json" || unknown "the pod cannot be read"
    staging "do" "$issue" kill launcher >/dev/null || unknown "the launcher was not ended"
  fi
  if [ -n "$due" ]; then stays reports; else sleep "$hold"; fi
  work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
  look during || unknown "the pod's disk cannot be read"
  if [ "$case" = killed-launcher ]; then staging read "$issue" pod >"$dir/pod-after.json" || unknown "the pod cannot be read"; fi
fi
staging met "$issue" | matched_in "$rules" >"$dir/matched.json" || unknown "nobody can read which requests the fault met"
printf '   the fault met %s\n' "$(jq -c . "$dir/matched.json")"
if [ -n "$ended" ]; then
  staging off "$issue" dispatch || unknown "the fault did not end"
  within 600 "the late report has its answer" answered || true
fi
staging off "$issue" || unknown "the fault did not end"
faulty=''
if [ -n "$lost" ]; then
  if [ "$case" != lost-disk-counted ]; then
    within 3600 "Dispatch has the report of a new agent" counted || true
    sleep 120
    look end || printf null >"$dir/disk-end.json"
  fi
elif [ -n "$declares" ]; then
  within 600 "the saved wait has its answer" wait_answered || true
  if [ "$case" = wait-killed-daemon-down ]; then start_daemon; fi
  within 5400 "Dispatch has the report" after_wait || true
  sleep 60
elif [ "$due" = alone ]; then
  within 5400 "Dispatch has the report" counted || true
  within 1800 "the pod is replaced" moved || look end || unknown "the pod's disk cannot be read"
elif [ -n "$ended" ]; then
  if within 1800 "the next agent has its task" started && [ "$planted" = next-run-sends ]; then
    staging "do" "$issue" copy-saved agent >/dev/null || unknown "the next run sent no copy of the late report"
  fi
  within 1800 "Dispatch has the report of the next agent" next_counted || true
  sleep 120
  look last || unknown "the pod's disk cannot be read"
  staging read "$issue" pod >"$dir/pod-after.json" || unknown "the pod cannot be read"
  started || true
elif [ -n "$late" ]; then
  if [ "$case" = no-answer ]; then within 900 "every saved report has its answer" answered || true; fi
elif [ -z "$control" ]; then
  within 900 "every saved report has its answer" answered || true
  work_now "$dir/after.json" || unknown "Dispatch cannot be read after the fault"
  if [ "$case" = killed-daemon-down ]; then start_daemon; fi
  if [ "$case" = replaced ]; then within 1800 "the pod is replaced" moved || true; fi
  end=$((SECONDS + 120))
  while [ "$SECONDS" -lt "$end" ]; do
    looked || true
    sleep 5
  done
  if [ "$case" = refused ]; then within 900 "each refusal was told" heard || true; fi
  looked || unknown "nobody can read the pod's disk or who was told of a refusal"
fi
work_now "$dir/later.json" || unknown "Dispatch cannot be read after the fault"
staging read "$issue" sent >"$dir/sent.json" || unknown "nobody can read who sent the reports"
if [ -n "$lost" ] && [ "$case" != lost-disk-counted ] &&
  commit=$(jq -er '[.[] | select(.receipt != null)][0].facts[2] | strings' "$dir/later.json"); then
  status=$(github "repos/$repo/compare/$pushed...$commit" --jq .status) || unknown "GitHub cannot compare $pushed with $commit"
  jq --arg commit "$commit" --arg status "$status" '. + {$commit, $status}' "$dir/branch.json" >"$dir/branch-now.json" &&
    mv "$dir/branch-now.json" "$dir/branch.json"
fi

judge_of='judge'
of=("$case" "$dir")
if [ -n "$lost" ]; then
  judge_of=judge_lost
elif [ -n "$late" ]; then
  judge_of=judge_late
elif [ -n "$ended" ]; then
  judge_of=judge_ended of=("$dir")
elif [ "$due" = alone ]; then
  judge_of=judge_waiting of=("$dir")
elif [ -n "$declares" ]; then
  judge_of=judge_declared
fi
wrong=$("$judge_of" "${of[@]}" && { [ "$case" != refused ] || judge_heard "$dir"; } && judge_senders "$dir") || unknown "the observations cannot be read"
if [ -n "$wrong" ] && [ -z "$planted" ]; then wrong=$(worst "$wrong"); fi
label="$program $case"
if [ -n "$control" ] || [ "$case" = lost-disk ]; then
  :
elif [ -n "$ended" ]; then
  label+=", whose launch ended while it waited"
elif [ "$planted" = end-pod ]; then
  label+=", with the pod deleted while the case needs it"
elif [ -n "$due" ]; then
  label+=", with its replacement due for longer than pod_update_grace_minutes"
elif [ -n "$lost" ]; then
  label+=", watched for $hold seconds after the loss"
elif [ "$case" = no-answer ]; then
  label+=", with the fault for $hold seconds after the save and over a restart of the daemon"
elif [ -n "$late" ]; then
  label+=", watched for $hold seconds after the save and over a restart of the daemon"
else
  label+=", with the fault for $hold seconds"
fi
case $case in
  killed-daemon-down) label+=" and without a daemon until the report had its answer" ;;
  killed-launcher | wait-killed-launcher) label+=" and a launcher that started again" ;;
  wait-killed-daemon-down) label+=" and without a daemon until the wait had its answer" ;;
esac
if [ -n "$planted" ]; then
  printf '   the judge said of the planted fault: %s\n' "${wrong:-nothing}"
  label+=", the judge sees the control $planted"
  if [ "$planted" = unsaved ] && arrived "$dir"; then wrong+=$'\nUNKNOWN Dispatch has the report that was to be lost'; fi
  wrong=$(judge_planted "$planted" "$wrong")
fi
conclude "$label" "$wrong"
