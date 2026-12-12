#!/usr/bin/env bash
# Samples the daemon's durable consumers for INFRA-9065's c-production check (reading 4): from now
# until --until, every --every seconds (60 by default), it runs `legion state --json` with the
# arguments after `--` (the daemon to read, as `legion state` takes it) and appends one JSON line to
# --out: the sample's time `at`, the daemon's `project`, `startedAt` and `boots`, and for each
# consumer its `name`, `waiting`, `oldestAgeSeconds`, `stalled` and `unavailable`, which the daemon
# reads fresh from JetStream at each read. Only standard output is parsed; standard error is kept
# only when the read fails. A read that fails, or answers no state, appends `{at, error}`, which
# scripts/e2e/consumer-lag-judge.sh does not count.
#   consumer-lag-sample.sh --until E --out FILE [--every SECONDS] [-- legion state arguments...]
# LEGION names the legion executable (`legion` by default).
set -euo pipefail
until= out= every=60
while [ "$#" -gt 0 ]; do
  case "$1" in
    --until) until=${2:?}; shift 2 ;;
    --out) out=${2:?}; shift 2 ;;
    --every) every=${2:?}; shift 2 ;;
    --) shift; break ;;
    *) echo "consumer-lag-sample: unknown option $1" >&2; exit 2 ;;
  esac
done
[ -n "$until" ] && [ -n "$out" ] || { echo 'consumer-lag-sample: --until and --out are required' >&2; exit 2; }
end=$(date -u -d "$until" +%s) || { echo "consumer-lag-sample: invalid --until $until" >&2; exit 2; }
[[ $every =~ ^[1-9][0-9]*$ ]] || { echo "consumer-lag-sample: --every is a whole number of seconds" >&2; exit 2; }
legion=${LEGION:-legion}
errors=$(mktemp)
trap 'rm -f "$errors"' EXIT
while :; do
  began=$(date -u +%s)
  [ "$began" -lt "$end" ] || break
  at=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  if body=$("$legion" state --json "$@" 2>"$errors") &&
    line=$(jq -c --arg at "$at" '{at: $at, project: .daemon.project, startedAt: .daemon.startedAt, boots: .daemon.boots,
      consumers: [.consumers[] | {name, waiting, oldestAgeSeconds, stalled, unavailable}]}' <<<"$body" 2>/dev/null) &&
    [ -n "$line" ]; then
    printf '%s\n' "$line" >>"$out"
  else
    failure=$(cat "$errors")
    [ -n "$failure" ] || failure=${body:-}
    jq -cn --arg at "$at" --arg error "${failure:0:500}" '{at: $at, error: (if $error == "" then "no state" else $error end)}' >>"$out"
  fi
  left=$((began + every - $(date -u +%s)))
  [ "$left" -le 0 ] || sleep "$left"
done
