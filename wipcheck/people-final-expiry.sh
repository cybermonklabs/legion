#!/usr/bin/env bash
# people-final-expiry.sh BASELINE DELAYS: waves in whose middle each broker's kept answer about the person runs out, first with 2,000 sessions, which ends the job where the driver breaks, then with 21,700
set -uo pipefail
export GOMAXPROCS=8 LEGION_FOLLOWER_RUN_CLASS=build-nosandbox LEGION_FOLLOWER_RUN_CPUS=16 LEGION_FOLLOWER_RUN_MEMORY=40Gi LEGION_FOLLOWER_RUN_POSTGRES_CPUS=8 LEGION_FOLLOWER_RUN_POSTGRES_MEMORY=4Gi LEGION_FOLLOWER_RUN_POSTGRES_DISK=24Gi
E=/work/follower-evidence; mkdir -p "$E"
echo "EXPIRY_TREE $(git diff --name-only "$3" HEAD -- . ':!wipcheck' | tr '\n' ' ')"
waves() { # NAME SESSIONS DELAYS MIDDLE
  LEGION_FOLLOWER_EXPIRY=$3 LEGION_FOLLOWER_MIDDLE_MS=$4 bash scripts/e2e/login-dispatch-follower.sh --case wave --baseline "$1" --sessions "$2" --rounds 1 --evidence-dir "$E/$5" >"$E/$5.log" 2>&1
  grep -aE '^(FOLLOWER .*"kind":"(round|expiry|configuration)"|--- (PASS|FAIL):|FAIL|PASS|panic:|login-dispatch-follower:)|_test\.go:[0-9]+:' "$E/$5.log" | cut -c1-1800
  grep -q '^--- PASS: TestFollowerLoad' "$E/$5.log"; local rc=$?; echo "EXPIRY_$5_EXIT $rc"; return "$rc"
}
waves "$1" 2000 80 100 short || exit 1
waves "$1" 21700 "$2" 1500 full
