# shellcheck shell=bash disable=SC2034

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
set +e
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/v36-judges.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
wrong=0

expect() {
  if [ "$2" = "$3" ]; then
    printf 'ok    %s\n' "$1"
  else
    printf 'WRONG %s: got %s, want %s\n' "$1" "$2" "$3"
    wrong=$((wrong + 1))
  fi
}

checks_file=$scratch/checks.jsonl
case_work=$scratch/case
mkdir -p "$case_work"
checks_of() {
  : >"$checks_file"
  "$@" >/dev/null 2>&1
  jq -sc 'map([.check, .holds])' "$checks_file"
}

judges_wrong() {
  printf '%s wrong\n' "$wrong"
  [ "$wrong" = 0 ]
}

marked='{"token":"t","state":"retired","generation":1,"session":"s1","locator":null,"retired_at_write_mark":7,"last_start_row":3}'
unmarked='{"token":"t","state":"retired","generation":1,"session":"s1","locator":null,"retired_at_write_mark":0,"last_start_row":3}'
quiet='{"token":"t","state":"queued","generation":1,"session":"s1","locator":null,"last_start_row":3}'
ran_older='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{},"last_start_row":5}'
ran_newer='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{},"last_start_row":9}'
ran_unstarted='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{},"last_start_row":3}'
older='{"id":5,"write_mark":6}'
later='{"id":5,"write_mark":8}'
obs() {
  jq -cn --argjson b "$1" --argjson a "$2" --argjson p "$3" --argjson n "$4" --argjson s "${5:-$older}" --argjson up "${6:-true}" --argjson w "${7:-null}" \
    '{before: $b, start: $s, after: $a, startPending: $p, standins: $n, serving: $up, samples: $w}'
}
quiet_window='[{"row":null,"claim":{"state":"queued","generation":1,"last_start_row":3}},{"row":null,"claim":{"state":"queued","generation":1,"last_start_row":3}}]'
run6_before='{"over":null,"state":"retired","token":"legion-proof-proof-1-implementer","locator":null,"retired_at_write_mark":1,"retired":true,"session":"a820fc9aa95f05d1","generation":1,"stopped_at":"2026-12-28T00:51:28.530349+00:00","suspended_by":"","end_kept_task":null,"last_start_row":0,"release_stopped":null}'
fenced='{"over":false,"state":"queued","token":"legion-proof-proof-1-implementer","locator":null,"retired":null,"session":"a820fc9aa95f05d1","generation":1,"stopped_at":null,"suspended_by":null,"end_kept_task":true,"last_start_row":0,"release_stopped":false,"retired_at_write_mark":null,"stopped_start_row":1,"outbox_position":1}'
both='{"column":true,"operator":true}'
column_only='{"column":true,"operator":false}'
neither='{"column":false,"operator":false}'
read_as() { jq -c --argjson f "$1" --argjson o "$2" '. + {stop_forms: $f, converted_stop_row: $o}' <<<"$3"; }
five='{"notStartedAtBoot":true,"workflowBootRestart":true,"stopKeptAfterDeliver":true,"olderStartNeverRuns":true,"newerStartRunsOnce":true}'
fp='{"md5":"a","counts":{"column":3}}'
stop_finding='migration 20261225235303 condition claim.retired.stop_marked rows 1 issues PROOF-1'
stop_line="legion daemon: the upgrade precheck stopped the boot before any schema change: $stop_finding"
