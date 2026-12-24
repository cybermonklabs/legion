#!/usr/bin/env bash
# slot.sh <command...>: run the command holding the one build slot (build.lock), waiting for it.
# One slot: a compile of the api package alone holds about 5.5 GiB, and two at once neared the
# pod's 16 GiB limit. The lock fd is closed in the command (flock -o semantics).
L1=/legion/scratch/tmp/impl/build.lock L2=/legion/scratch/tmp/impl/build2.lock
touch "$L1" "$L2"
while :; do
  for L in "$L1"; do
    if flock -n -o -E 75 "$L" "$@"; then exit 0; else s=$?; [ "$s" -ne 75 ] && exit "$s"; fi
  done
  sleep 5
done
