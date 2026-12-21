#!/usr/bin/env bash
# packages/envoy/scripts/clickhouse-identity-rig.test.sh
#
# Drives clickhouse-identity-rig.sh's judge over recorded publisher and store files, so it starts no
# NATS server and no ClickHouse. A store file holds each id, its rows in events.bus and its rows in
# the table keyed by the owner's id. A store that holds every message the reader reads, none of the
# messages it does not read, and each read message as one row in the keyed table is a pass, also
# when events.bus holds one twice (Verification v189: a second raw row is reported as a number);
# one that lacks a message, holds an unread one, or holds a read message as other than one keyed
# row is not, an empty store included; with RIG_COUNT_RAW=1 a message held twice fails too; and a
# publisher that published no message the reader reads is UNKNOWN, since nothing was enumerated.
# Also checks that the rig refuses arguments it does not take, a run with no work directory, and a
# run that names no nats-server, though one is on PATH, before it starts anything.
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
printf 'c-000000\t1\t1\nc-000001\t1\t1\n' >"$WORK/once.tsv"
printf 'c-000000\t1\t1\n' >"$WORK/missing.tsv"
printf 'c-000000\t2\t1\nc-000001\t1\t1\n' >"$WORK/twice.tsv"
printf 'c-000000\t2\t2\nc-000001\t1\t1\n' >"$WORK/keyed-twice.tsv"
printf 'c-000000\t1\t0\nc-000001\t1\t1\n' >"$WORK/keyed-none.tsv"
printf 'c-000000\t1\t1\nc-000001\t1\t1\nc-000002\t1\t1\n' >"$WORK/unread.tsv"
: >"$WORK/empty.tsv"
printf 'c-000002\tnotifications.agent.rig.ses_rig\tfalse\tENVOY_NOTIFICATIONS\t2\t2026-12-17T00:00:02Z\n' >"$WORK/unread-only.tsv"

check_row "a store holding each read message once" 0 "PASS stored 2 of 2, missing 0, unread stored 0, stored more than once 0" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/once.tsv"
check_row "a store lacking a message" 0 "FAIL stored 1 of 2, missing 1" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/missing.tsv"
check_row "a store holding a message twice, one row per id in the typed view" 0 "PASS stored 2 of 2, missing 0, unread stored 0, stored more than once 1" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/twice.tsv"
check_row "a message with a second raw row is one row under its owner's id in the keyed table" 0 "stored more than once 1; one row per owner's id: 2 of 2" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/twice.tsv"
check_row "a store lacking a message holds one row for fewer owner's ids" 0 "; one row per owner's id: 1 of 2" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/missing.tsv"
check_row "a keyed table holding a read message twice" 0 "FAIL stored 2 of 2, missing 0, unread stored 0, stored more than once 1; one row per owner's id: 1 of 2" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/keyed-twice.tsv"
check_row "a keyed table lacking a read message events.bus holds" 0 "FAIL stored 2 of 2, missing 0, unread stored 0, stored more than once 0; one row per owner's id: 1 of 2" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/keyed-none.tsv"
check_row "a store holding a message twice, counted on raw rows" 0 "FAIL stored 2 of 2, missing 0, unread stored 0, stored more than once 1 [raw]" \
  env RIG_COUNT_RAW=1 "$RIG" judge "$WORK/published.tsv" "$WORK/twice.tsv"
check_row "a store holding a message the reader does not read" 0 "FAIL stored 2 of 2, missing 0, unread stored 1" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/unread.tsv"
check_row "an empty store" 0 "FAIL stored 0 of 2, missing 2" \
  "$RIG" judge "$WORK/published.tsv" "$WORK/empty.tsv"
check_row "a publisher of no message the reader reads" 0 "UNKNOWN published no message the reader reads" \
  "$RIG" judge "$WORK/unread-only.tsv" "$WORK/once.tsv"
check_row "judge with one file" 2 "usage: clickhouse-identity-rig.sh judge <published> <stored>" \
  "$RIG" judge "$WORK/published.tsv"
check_row "an argument the rig does not take" 2 "usage: clickhouse-identity-rig.sh" \
  "$RIG" run
check_row "a run with no work directory" 1 "RIG_DIR names the work directory" \
  env -u RIG_DIR "$RIG"
mkdir -p "$WORK/path-bin"
printf '#!/bin/sh\necho "nats-server: v2.15.4"\n' >"$WORK/path-bin/nats-server"
chmod +x "$WORK/path-bin/nats-server"
check_row "a run that names no nats-server, with one on PATH" 1 "RIG_NATS_SERVER names" \
  env -u RIG_NATS_SERVER -u RIG_CALLOUTD -u RIG_CLICKHOUSERIG -u RIG_REDPANDA_CONNECT \
  RIG_DIR="$WORK/run" PATH="$WORK/path-bin:$PATH" "$RIG"

if [ "$failures" -ne 0 ]; then
  echo "clickhouse-identity-rig.test.sh: $failures rows failed"
  exit 1
fi
echo "clickhouse-identity-rig.test.sh: every row passed"
