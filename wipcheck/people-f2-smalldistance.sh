#!/usr/bin/env bash
set -uo pipefail
printf 'F2_SMALL_DISTANCE_HEAD %s\n' "$(git rev-parse HEAD)"
mkdir -p /work/follower-evidence
bash scripts/e2e/login-dispatch-follower.sh --case distance --sessions 300 --rounds 1 --baseline 46d9861aafd4a40639ace02ec74444978f6b0b79 --evidence-dir /work/follower-evidence/distance
rc=$?
printf 'F2_SMALL_DISTANCE_EXIT %d\n' "$rc"
exit "$rc"
