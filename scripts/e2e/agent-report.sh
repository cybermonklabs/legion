#!/usr/bin/env bash
# One case of "a report arrives once" on staging, with a real agent.
#
#   agent-report.sh --program NAME --case CASE --spec-file FILE --run-dir DIR
#   agent-report.sh --self-test
#
# CASE is one of:
#   away      Dispatch does not answer the agent's pod for AGENT_REPORT_HOLD seconds (default 900)
#   refused   as away, and FILE asks for a report whose content Dispatch refuses. The worker may report again
#             after it hears the refusal
#   replaced  as away, and a replacement of the pod is due in that time
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
# AGENT_REPORT_FAULT is an absolute executable of the staging environment. It is called as
#   FAULT on|off CASE ISSUE     starts or ends the fault
#   FAULT disk CASE ISSUE       prints {"pod": UID, "reports": [{"key": K, "attempt": ID, "launch": N, "answer": TEXT}...]}:
#                               each report saved on the pod's disk, with Dispatch's answer as it came, or null
#   FAULT held CASE ISSUE       prints {"pod": UID, "reason": TEXT}: the daemon's last word on why it does not
#                               replace the pod yet, or null
#   FAULT told CASE ISSUE       prints {"architect": [TEXT...], "worker": [TEXT...]}: what each was told of a refusal
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }

# The implementer's work as Dispatch records it: attempts, launches and the receipt of each, with its launch.
work_of() {
  jq '[.attempts[] | select((.role_type // .definition.role_type // "") == "implementer")
    | {id, launches: (.launches | length), receipt: (.report.id // null), from: (.report.launch // null), status: (.report.status // null)}]' "$1"
}

# judge CASE DIR reads during.json, after.json and later.json (the work), disk-before.json, disk-during.json,
# disk-after.json and disk-end.json (the pod), refused.json (the reports that Dispatch refused), held.json and
# told.json. It prints one line for each observation that is missing, else one for each thing that is wrong.
judge() {
  jq -rn --arg case "$1" \
    --slurpfile during "$2/during.json" --slurpfile after "$2/after.json" --slurpfile later "$2/later.json" \
    --slurpfile before "$2/disk-before.json" --slurpfile disk "$2/disk-during.json" \
    --slurpfile answered "$2/disk-after.json" --slurpfile end "$2/disk-end.json" \
    --slurpfile refused "$2/refused.json" --slurpfile held "$2/held.json" --slurpfile told "$2/told.json" '
    def which: {key, attempt, launch};
    ($during[0]) as $d | ($after[0]) as $a | ($later[0]) as $l | ($told[0]) as $t |
    ($before[0].pod) as $pod |
    ([$before[0].reports[]? | select(.answer == null and (.key // "") != "" and IN($disk[0].reports[]?))] | first) as $saved |
    ([$refused[0][]?, $answered[0].reports[]?, $end[0].reports[]? | select(which == ($saved | which) and .answer != null)
      | .answer | fromjson? | select(.code != null)] | first) as $reason |
    [
      (if all($before[0].pod, $disk[0].pod, $answered[0].pod; type == "string" and . != "") | not
        then "UNKNOWN the ID of the pod is missing" else empty end),
      (if any($d[]; .id == $saved.attempt and .launches == $saved.launch) | not
        then "UNKNOWN the saved report of the first launch is missing" else empty end),
      (if any(($a + $l)[]; .receipt != null and (.status == null or .from == null))
        then "UNKNOWN the status or the launch of a receipt is missing" else empty end),
      (if $case == "replaced" and ($held[0].pod != $pod
          or ($held[0].reason // "" | split("the pod \($pod) holds ")[1] // "" | test("^[1-9][0-9]* unsent report") | not))
        then "UNKNOWN no replacement of the pod was due and held for its report" else empty end),
      (if $case == "replaced" and $answered[0].pod != $pod
        then "UNKNOWN which came first, the answer to the report or the new pod" else empty end),
      (if $case == "replaced" and (($end[0].pod // "") == "" or ($end[0].reports | type) != "array")
        then "UNKNOWN the pod after the answer, or its list of reports, is missing" else empty end),
      (if $case == "refused" and ($reason.code // "") == "" then "UNKNOWN nobody saw why Dispatch refused the report" else empty end),
      (if [$t.architect, $t.worker | type] != ["array", "array"] then "UNKNOWN what the agents were told is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[] else
    (if ($d | map(select(.receipt != null)) | length) != 0 then "Dispatch had a report during the fault" else empty end),
    (if $disk[0].pod != $pod then "the pod was replaced while its report had no answer" else empty end),
    (if any($answered[0].reports[]; .answer == null) then "a report still has no answer" else empty end),
    (if $case == "replaced" and $end[0].pod == $pod then "the pod was not replaced after its report had an answer" else empty end),
    (if any($end[0].reports[]?; which == ($saved | which) and .answer == null) then "the report has no answer on the new pod" else empty end),
    (if $case == "refused" then
      (if ($t.architect | length) != 1 then "the architect was told \($t.architect | length) times, want once" else empty end),
      (if ($t.worker | length) != 1 then "the worker was told \($t.worker | length) times, want once" else empty end),
      (if all(($t.architect + $t.worker)[]; contains($reason.code) and contains($reason.error | tojson[1:-1])) | not
        then "a text about the refusal does not give Dispatch\u0027s reason, \($reason.code)" else empty end)
    else
      (if $reason != null then "the disk has a refusal of the report, \($reason.code)" else empty end),
      ($a | map(select(.receipt != null))) as $receipts |
      (if ($receipts | length) != 1 then "Dispatch has \($receipts | length) reports, want one" else empty end),
      ($receipts[], ($l[] | select(.receipt != null)) | (if .status != "accepted" and .status != "applied" then "Dispatch has the report as \(.status)" else empty end),
        (if .id != $saved.attempt or .from != $saved.launch then "the receipt is from launch \(.from) of \(.id), and the report from another" else empty end)),
      (if any($a, $l; map({id, launches}) != ($d | map({id, launches}))) then "an agent started again for work that was done" else empty end),
      (if ($l | map(.receipt)) != ($a | map(.receipt)) then "the receipt changed after the first answer" else empty end)
    end)
    end'
}

self_test() {
  local work faults=0
  work=$(mktemp -d)
  # shellcheck disable=SC2064 # the directory of now
  trap "rm -rf '$work'" EXIT
  local waits='{"key":"k","attempt":"a","launch":1,"answer":null}' other='{"key":"other","attempt":"a","launch":1,"answer":'
  local keyless='{"pod":"p","reports":[{"attempt":"a","launch":1,"answer":null}]}'
  local answer='{\"code\":\"REPORT_INVALID\",\"error\":\"no head\"}' done_=',"receipt":"r","from":1,"status":"applied"}'
  good() {
    printf '[{"id":"a","launches":1,"receipt":null,"from":null,"status":null}]' >"$work/during.json"
    printf '{"pod":"p","reports":[{"key":"k","attempt":"a","launch":1,"answer":null}]}' | tee "$work/disk-before.json" >"$work/disk-during.json"
    printf '{"pod":"p","reports":[]}' | tee "$work/disk-after.json" >"$work/disk-end.json"
    printf '[{"id":"a","launches":1%s]' "$done_" | tee "$work/after.json" >"$work/later.json"
    printf '{"architect":[],"worker":[]}' >"$work/told.json"
    printf null | tee "$work/refused.json" >"$work/held.json"
    case $1 in
      refused)
        cp "$work/during.json" "$work/after.json"
        cp "$work/during.json" "$work/later.json"
        printf '[{"key":"k","attempt":"a","launch":1,"answer":"%s"}]' "$answer" >"$work/refused.json"
        printf '{"architect":["refused: %s"],"worker":["refused: %s"]}' "$answer" "$answer" >"$work/told.json"
        ;;
      replaced)
        printf '{"pod":"p","reason":"the pod p holds 1 unsent reports"}' >"$work/held.json"
        printf '{"pod":"q","reports":[]}' >"$work/disk-end.json"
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
  expect away ""
  expect replaced ""
  expect refused ""
  expect refused "" after.json '[{"id":"a","launches":1'"$done_]"
  expect away "Dispatch had a report during the fault" during.json '[{"id":"a","launches":1'"$done_]"
  expect away "Dispatch has 0 reports" after.json '[{"id":"a","launches":1,"receipt":null}]'
  expect away "Dispatch has 2 reports" after.json '[{"id":"a","launches":1'"$done_"',{"id":"b","launches":1'"$done_]"
  expect away "started again" after.json '[{"id":"a","launches":2'"$done_]"
  expect away "started again" later.json '[{"id":"a","launches":2'"$done_]"
  expect away "receipt changed" later.json '[{"id":"a","launches":1,"receipt":"s","from":1,"status":"applied"}]'
  expect away "as rejected" after.json '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"rejected"}]'
  expect away "from launch 2" after.json '[{"id":"a","launches":1,"receipt":"r","from":2,"status":"applied"}]'
  expect away "still has no answer" disk-after.json '{"pod":"p","reports":[{"key":"k","attempt":"a","launch":1,"answer":null}]}'
  expect away "UNKNOWN the saved report" disk-during.json '{"pod":"p","reports":[]}'
  expect away "UNKNOWN the saved report" disk-during.json '{"pod":"p","reports":[{"key":"k","attempt":"a","launch":2,"answer":null}]}'
  expect away "UNKNOWN the saved report" disk-during.json '{"pod":"p","reports":[{"key":"other","attempt":"a","launch":1,"answer":null}]}'
  expect away "UNKNOWN the saved report" disk-before.json '{"pod":"p","reports":['"$waits,$waits"']}' disk-during.json '{"pod":"p","reports":[]}'
  expect away "has a refusal of the report" disk-after.json '{"pod":"p","reports":[{"key":"k","attempt":"a","launch":1,"answer":"'"$answer"'"}]}'
  expect away "as rejected" later.json '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"rejected"}]'
  expect away "from launch 2" later.json '[{"id":"a","launches":1,"receipt":"r","from":2,"status":"applied"}]'
  expect away "" later.json '[{"id":"a","launches":1,"receipt":"r","from":1,"status":"accepted"}]'
  expect away "UNKNOWN the status" after.json '[{"id":"a","launches":1,"receipt":"r","from":1}]'
  expect replaced "pod was replaced" disk-during.json '{"pod":"q","reports":[{"key":"k","attempt":"a","launch":1,"answer":null}]}'
  expect replaced "UNKNOWN the ID of the pod" disk-during.json '{"reports":[{"key":"k","attempt":"a","launch":1,"answer":null}]}'
  expect replaced "UNKNOWN no replacement" held.json null
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"p","reason":"a worker of the pod is busy"}'
  expect replaced "UNKNOWN no replacement" held.json '{"pod":"p","reason":"it is not known if the pod p holds unsent reports: timeout"}'
  expect replaced "" held.json '{"pod":"p","reason":"the pod p holds 2 unsent reports"}'
  expect replaced "UNKNOWN which came first" disk-after.json '{"pod":"q","reports":[]}'
  expect replaced "UNKNOWN the pod after the answer" disk-end.json '{"pod":"q"}'
  expect replaced "UNKNOWN the pod after the answer" disk-end.json '{"pod":"q","reports":null}'
  expect replaced "was not replaced after" disk-end.json '{"pod":"p","reports":[]}'
  expect replaced "no answer on the new pod" disk-end.json '{"pod":"q","reports":['"$waits"']}'
  expect replaced "" disk-end.json '{"pod":"q","reports":['"$other"'null}]}'
  expect refused "architect was told 0 times" told.json '{"architect":[],"worker":["'"$answer"'"]}'
  expect refused "architect was told 2 times" told.json '{"architect":["'"$answer"'","'"$answer"'"],"worker":["'"$answer"'"]}'
  expect refused "worker was told 0 times" told.json '{"architect":["'"$answer"'"],"worker":[]}'
  expect refused "does not give Dispatch's reason" told.json '{"architect":["REPORT_CONFLICT: no head"],"worker":["'"$answer"'"]}'
  expect refused "does not give Dispatch's reason" told.json '{"architect":["'"$answer"'"],"worker":["REPORT_INVALID"]}'
  expect refused "UNKNOWN nobody saw" refused.json null
  expect refused "UNKNOWN nobody saw" refused.json '['"$other"'"'"$answer"'"}]'
  expect refused "" refused.json '['"$other"'"{\"code\":\"OTHER\",\"error\":\"x\"}"},{"key":"k","attempt":"a","launch":1,"answer":"'"$answer"'"}]'
  expect refused "UNKNOWN nobody saw" refused.json '[{"key":"k","attempt":"a","launch":2,"answer":"'"$answer"'"}]'
  expect refused "UNKNOWN nobody saw" refused.json '[{"key":"k","attempt":"b","launch":1,"answer":"'"$answer"'"}]'
  expect replaced "UNKNOWN the saved report" disk-before.json "$keyless" disk-during.json "$keyless"
  expect replaced "UNKNOWN the saved report" disk-before.json "${keyless/\"attempt\"/\"key\":\"\",\"attempt\"}" disk-during.json "${keyless/\"attempt\"/\"key\":\"\",\"attempt\"}"
  expect refused "UNKNOWN what the agents were told" told.json '{"architect":["'"$answer"'"]}'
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
case $case in away | refused | replaced) ;; *) unknown "case '$case'" ;; esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ -x "${AGENT_REPORT_FAULT:-}" ] || unknown "AGENT_REPORT_FAULT names no executable"
hold=${AGENT_REPORT_HOLD:-900}

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
work_now() {
  dispatch api --path "/api/v2/issues/$issue/workflow" >"$dir/workflow.json" || return 1
  work_of "$dir/workflow.json" >"$1"
}
fault() { "$AGENT_REPORT_FAULT" "$1" "$case" "$issue"; }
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
works() { work_now "$dir/before.json" && jq -e 'any(.[]; .launches > 0)' "$dir/before.json" >/dev/null; }
saved() { fault disk >"$dir/disk-before.json" && jq -e 'any(.reports[]; .answer == null)' "$dir/disk-before.json" >/dev/null; }
# A refused report leaves the disk when a corrected one counts, so each reading keeps what it saw of a refusal.
answered() {
  fault disk >"$dir/disk-after.json" || return 1
  jq -e '[.reports[] | select(.answer != null and (.answer | fromjson? | .code) != null)] | select(length > 0)' \
    "$dir/disk-after.json" >"$dir/refused-now.json" && mv "$dir/refused-now.json" "$dir/refused.json"
  jq -e 'all(.reports[]; .answer != null)' "$dir/disk-after.json" >/dev/null
}
moved() { fault disk >"$dir/disk-end.json" && jq -e --slurpfile before "$dir/disk-before.json" '.pod != $before[0].pod and (.reports | type) == "array"' "$dir/disk-end.json" >/dev/null; }

runner create --case "agent-report-$program-$case" --spec-file "$spec"
issue=$(jq -er .issue "$dir/manifest.json")
faulty=''
finish() {
  local status=$?
  if [ -n "$faulty" ] && ! fault off; then printf 'the fault is still on for %s\n' "$issue" >&2; fi
  runner capture --label end >/dev/null || true
  runner cleanup --abort || printf 'cleanup of %s failed\n' "$issue" >&2
  exit "$status"
}
trap finish EXIT

runner start
within 3600 "an implementer works" works || unknown "no implementer started"
faulty=yes
fault on
within 3600 "a report is saved and not sent" saved || unknown "the agent saved no report during the fault"
sleep "$hold"
work_now "$dir/during.json" || unknown "Dispatch cannot be read from here"
fault disk >"$dir/disk-during.json" || unknown "the pod's disk cannot be read"
printf null | tee "$dir/refused.json" "$dir/held.json" >"$dir/disk-end.json"
if [ "$case" = replaced ]; then fault held >"$dir/held.json" || unknown "nobody can read why the pod stays"; fi
fault off
faulty=''
within 900 "every saved report has its answer" answered || true
work_now "$dir/after.json" || unknown "Dispatch cannot be read after the fault"
sleep 120
work_now "$dir/later.json" || unknown "Dispatch cannot be read after the fault"
fault told >"$dir/told.json" || unknown "nobody can read what the agents were told"

if [ "$case" = replaced ]; then within 1800 "the pod is replaced" moved || true; fi

wrong=$(judge "$case" "$dir") || unknown "the observations cannot be read"
case $wrong in
  '') printf 'ok %s %s\n' "$program" "$case" ;;
  UNKNOWN*) unknown "$program $case: ${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL %s %s\n%s\n' "$program" "$case" "$wrong" >&2
    exit 1
    ;;
esac
