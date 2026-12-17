#!/usr/bin/env bash
# packages/envoy/scripts/clickhouse-identity-rig.test.sh
#
# Drives clickhouse-identity-rig.sh's judge over recorded publisher and store files, so it starts no
# NATS server and no ClickHouse: a store that holds every message ClickHouse reads once, and none of
# the messages it does not read, is a pass; one that lacks a message, holds one twice, or holds an
# unread one is not, an empty store included; and a publisher that published no message ClickHouse
# reads is UNKNOWN, since nothing was enumerated. Also checks that the rig refuses arguments it does
# not take, and a run with no work directory before it starts anything.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RIG="$SCRIPT_DIR/clickhouse-identity-rig.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
failures=0

# check_row runs the rig with the arguments after $1, $2 and $3, and reports whether it exited $2
# with $3 in its output.
check_row() {
  local name="$1" want_code="$2" want_text="$3"
  shift 3
  local out code
  set +e
  out="$("$@" 2>&1)"
  code=$?
  set -e
  if [ "$code" -eq "$want_code" ] && [[ "$out" == *"$want_text"* ]]; then
    echo "ok: $name"
  else
    echo "FAIL: $name: exit $code, want $want_code with \"$want_text\"; output: $out"
    failures=$((failures + 1))
  fi
}

tab=$'\t'
cat >"$WORK/published.tsv" <<EOF
c-000000${tab}notifications.dispatch.issue.RIG.RIG-1.updated${tab}true${tab}ENVOY_NOTIFICATIONS${tab}1${tab}2026-12-17T00:00:00Z
c-000001${tab}notifications.ci.workflow_job.rig${tab}true${tab}ENVOY_CI_EVENTS${tab}1${tab}2026-12-17T00:00:01Z
c-000002${tab}notifications.agent.rig.ses_rig${tab}false${tab}ENVOY_NOTIFICATIONS${tab}2${tab}2026-12-17T00:00:02Z
EOF
printf 'c-000000\t1\nc-000001\t1\n' >"$WORK/once.tsv"
printf 'c-000000\t1\n' >"$WORK/missing.tsv"
printf 'c-000000\t2\nc-000001\t1\n' >"$WORK/twice.tsv"
printf 'c-000000\t1\nc-000001\t1\nc-000002\t1\n' >"$WORK/unread.tsv"
: >"$WORK/empty.tsv"
printf 'c-000002\tnotifications.agent.rig.ses_rig\tfalse\tENVOY_NOTIFICATIONS\t2\t2026-12-17T00:00:02Z\n' >"$WORK/unread-only.tsv"

check_row "a store holding each read message once" 0 "PASS stored 2 of 2 once, missing 0, duplicated 0, unread stored 0" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/once.tsv"
check_row "a store lacking a message" 0 "FAIL stored 1 of 2 once, missing 1" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/missing.tsv"
check_row "a store holding a message twice" 0 "FAIL stored 1 of 2 once, missing 0, duplicated 1" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/twice.tsv"
check_row "a store holding a message ClickHouse does not read" 0 "FAIL stored 2 of 2 once, missing 0, duplicated 0, unread stored 1" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/unread.tsv"
check_row "an empty store" 0 "FAIL stored 0 of 2 once, missing 2" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/empty.tsv"
check_row "a publisher of no message ClickHouse reads" 0 "UNKNOWN published no message ClickHouse reads" \
  "$RIG" judge "$WORK/unread-only.tsv" "$WORK/once.tsv"
check_row "judge with one file" 2 "usage: clickhouse-identity-rig.sh judge <published> <stored>" \
  "$RIG" judge "$WORK/published.tsv"
check_row "an argument the rig does not take" 2 "usage: clickhouse-identity-rig.sh" \
  "$RIG" run
check_row "a run with no work directory" 1 "RIG_DIR names the work directory" \
  env -u RIG_DIR "$RIG"

if [ "$failures" -ne 0 ]; then
  echo "clickhouse-identity-rig.test.sh: $failures rows failed"
  exit 1
fi
echo "clickhouse-identity-rig.test.sh: every row passed"
