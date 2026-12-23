#!/usr/bin/env bash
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
    failure=$(cat "$errors")
    [ -n "$failure" ] || failure=${body:-legion state failed and printed nothing}
  elif [ -z "$body" ]; then
    failure='the state could not be read: empty body'
  elif ! line=$(jq -c --arg at "$at" '{at: $at, project: .daemon.project, startedAt: .daemon.startedAt, boots: .daemon.boots,
    consumers: [.consumers[] | {name, waiting, oldestAgeSeconds, lastHandledAt, stalled, unavailable}],
    intakeGiveUps: (if (.intakeGiveUps.consumers? | type) == "array" then [.intakeGiveUps.consumers[] | {name, open}] else null end)}' \
    <<<"$body" 2>"$errors") || [ -z "$line" ]; then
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
