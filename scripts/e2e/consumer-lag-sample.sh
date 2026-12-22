#!/usr/bin/env bash
# Samples the daemon's durable consumers for INFRA-9065's c-production check (reading 4): from now
# until --until, every --every seconds (60 by default), it runs `legion state --json` with the
# arguments after `--` (the daemon to read and the operator's bearer every state read presents, as
# `legion state` takes them: `--config <the pod's legion.yaml>`, whose operator_token_file it reads,
# or `--port <port> --operator-token-file <file>`; `--port` alone is answered 403) and appends one JSON line to
# --out: the sample's time `at`, the daemon's `project`, `startedAt` and `boots`, for each consumer
# its `name`, `waiting`, `oldestAgeSeconds`, `lastHandledAt` (when the daemon last acknowledged a
# message of it, or terminated one after a give-up), `stalled` and `unavailable`, which the daemon
# reads fresh from JetStream at each read, and `intakeGiveUps`, each entry of the state's
# intakeGiveUps.consumers as its `name` and `open`, or null when the body has no such list, never an
# empty list in its place. Only standard output is parsed. It ends the whole command after --limit
# seconds (60 by default), process start included. A read that fails or runs longer appends
# `{at, error}` with its standard error or its time; a read that succeeds with a body that is no
# state appends `{at, error}` naming why the body could not be read. scripts/e2e/consumer-lag-judge.sh
# does not count either. --reads N stops after N reads, before --until where that comes later (no
# limit by default); --every 0 starts each read as the last ends.
#   consumer-lag-sample.sh --until E --out FILE [--every SECONDS] [--reads N] [--limit SECONDS]
#     [-- legion state arguments...]
# LEGION names the legion executable (`legion` by default).
set -euo pipefail
until= out= every=60 reads= limit=60
while [ "$#" -gt 0 ]; do
  case "$1" in
    --until) until=${2:?}; shift 2 ;;
    --out) out=${2:?}; shift 2 ;;
    --every) every=${2:?}; shift 2 ;;
    --reads) reads=${2:?}; shift 2 ;;
    --limit) limit=${2:?}; shift 2 ;;
    --) shift; break ;;
    *) echo "consumer-lag-sample: unknown option $1" >&2; exit 2 ;;
  esac
done
[ -n "$until" ] && [ -n "$out" ] || { echo 'consumer-lag-sample: --until and --out are required' >&2; exit 2; }
end=$(date -u -d "$until" +%s) || { echo "consumer-lag-sample: invalid --until $until" >&2; exit 2; }
[[ $every =~ ^[0-9]+$ ]] || { echo "consumer-lag-sample: --every is a whole number of seconds" >&2; exit 2; }
[ -z "$reads" ] || [[ $reads =~ ^[1-9][0-9]*$ ]] || { echo "consumer-lag-sample: --reads is a whole number above 0" >&2; exit 2; }
[[ $limit =~ ^[1-9][0-9]*$ ]] || { echo "consumer-lag-sample: --limit is a whole number of seconds above 0" >&2; exit 2; }
legion=${LEGION:-legion}
errors=$(mktemp)
trap 'rm -f "$errors"' EXIT
count=0
while :; do
  began=$(date -u +%s)
  [ "$began" -lt "$end" ] || break
  at=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  failure=
  if body=$(timeout --kill-after=5 "$limit" "$legion" state --json "$@" 2>"$errors"); then
    status=0
  else
    status=$?
  fi
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    failure="legion state ran longer than $limit s"
  elif [ "$status" -ne 0 ]; then
    # The read failed: its standard error says why, else whatever it printed.
    failure=$(cat "$errors")
    [ -n "$failure" ] || failure=${body:-legion state failed and printed nothing}
  elif [ -z "$body" ]; then
    failure='the state could not be read: empty body'
  elif ! line=$(jq -c --arg at "$at" '{at: $at, project: .daemon.project, startedAt: .daemon.startedAt, boots: .daemon.boots,
    consumers: [.consumers[] | {name, waiting, oldestAgeSeconds, lastHandledAt, stalled, unavailable}],
    intakeGiveUps: (if (.intakeGiveUps.consumers? | type) == "array" then [.intakeGiveUps.consumers[] | {name, open}] else null end)}' \
    <<<"$body" 2>"$errors") || [ -z "$line" ]; then
    # The read succeeded but its body is no state: jq's own error says why, not the read's stderr.
    failure="the state could not be read: $(cat "$errors")"
  else
    printf '%s\n' "$line" >>"$out"
  fi
  [ -z "$failure" ] || jq -cn --arg at "$at" --arg error "${failure:0:500}" '{at: $at, error: $error}' >>"$out"
  count=$((count + 1))
  [ -z "$reads" ] || [ "$count" -lt "$reads" ] || break
  left=$((began + every - $(date -u +%s)))
  [ "$left" -le 0 ] || sleep "$left"
done
