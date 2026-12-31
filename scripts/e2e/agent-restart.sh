#!/usr/bin/env bash
# One case of "Legion notices that an agent is stuck" on staging, with a real agent.
#
#   agent-restart.sh --program NAME --case CASE --spec-file FILE --run-dir DIR
#   agent-restart.sh --self-test
#
# CASE is:
#   save-failure  the store that keeps the agent's conversation outside its pod refuses each write, first for
#                 30 seconds and then for 3 minutes, while the agent works. FILE asks for work of 15 minutes or more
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
[ "$case" = save-failure ] || unknown "case '$case'"
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ -x "${AGENT_RESTART_FAULT:-}" ] || unknown "AGENT_RESTART_FAULT names no executable"

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
fault() { env "$AGENT_RESTART_FAULT" "$1" "$case" "$issue"; }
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

runner create --case "agent-restart-$program-$case" --spec-file "$spec" || unknown "the issue was not made"
issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
runner start || unknown "the issue was not started"
end=$((SECONDS + 3600))
until works; do
  [ "$SECONDS" -lt "$end" ] || unknown "no implementer started"
  sleep 5
done
refuses 30 -short
refuses 180 ''

wrong=$(judge "$dir") || unknown "the observations cannot be read"
case $wrong in
  '') printf 'ok %s %s\n' "$program" "$case" ;;
  UNKNOWN*) unknown "$program $case: ${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL %s %s\n%s\n' "$program" "$case" "$wrong" >&2
    exit 1
    ;;
esac
