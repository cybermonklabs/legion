#!/usr/bin/env bash
# usage: launch.sh <log path without .log> <launcher arguments...>   waits until the pod has room, launches, and tries again where no job was made (exit 70)
set -uo pipefail
log=$1; shift
room() { awk '/AnonPages/{exit !($2 < 10.65*1048576)}' /proc/meminfo; }
for try in 1 2 3 4; do
  good=0; for ((n = 0; n < 240 && good < 3; n++)); do if room; then good=$((good + 1)); else good=0; fi; sleep 10; done
  [ $good = 3 ] || { echo "NO ROOM after 40 minutes"; exit 75; }
  echo "TRY $try at $(date -u +%H:%MZ), $(awk '/AnonPages/{printf "%.2f GiB", $2/1048576}' /proc/meminfo) used"
  "$LEGION_REMOTE_TEST" "$@" --owner engineering --project infra --out "$log.log" --tail 6; c=$?
  echo "EXIT $(basename "$log") $c"; [ $c = 70 ] || exit $c
done
exit 70
