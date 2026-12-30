#!/usr/bin/env bash
set -uo pipefail
printf 'F2_SMALL_WAVE_HEAD %s\n' "$(git rev-parse HEAD)"
mkdir -p /work/follower-evidence
bash scripts/e2e/login-dispatch-follower.sh --case wave --sessions 3000 --rounds 1 --baseline 46d9861aafd4a40639ace02ec74444978f6b0b79 --evidence-dir /work/follower-evidence/wave
rc=$?
printf 'F2_SMALL_WAVE_EXIT %d\n' "$rc"
exit "$rc"
