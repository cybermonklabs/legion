#!/usr/bin/env bash
# wave-stops.sh HEAD (PLAN SESSIONS REPS LENGTHS PLACE)...: waves with a standstill made on purpose, or watched for one
set -uo pipefail
export GOMAXPROCS=8 LEGION_FOLLOWER_RUN_CLASS=build-nosandbox LEGION_FOLLOWER_RUN_CPUS=16 LEGION_FOLLOWER_RUN_MEMORY=40Gi LEGION_FOLLOWER_RUN_POSTGRES_CPUS=8 LEGION_FOLLOWER_RUN_POSTGRES_MEMORY=4Gi LEGION_FOLLOWER_RUN_POSTGRES_DISK=24Gi
E=/work/follower-evidence; mkdir -p "$E"; head=$1; shift
echo "STOPS_TREE $(git diff --name-only "$head" HEAD -- . ':!wipcheck' | tr '\n' ' ')"
df -h /work | sed 's/^/STOPS_DISK /'; grep ' /work ' /proc/mounts | cut -c1-200 | sed 's/^/STOPS_DISK /'
grep -q '^/dev/md[0-9]* /work ' /proc/mounts || { echo STOPS_WRONG_DISK; exit 75; }
rc=0
while [ $# -ge 5 ]; do
  n=$1-$2; more=; [ "$1" = stops ] && more='c65258bb=65258bb2fefa40652fbdaddb3faa5b8662d0a88c cd7c39ff=d7c39fffa4a9ccdb801acebe5a50991aca0e7e2f'
  LEGION_FOLLOWER_PLAN=$1 LEGION_FOLLOWER_REPS=$3 LEGION_FOLLOWER_LENGTHS=$4 LEGION_FOLLOWER_MIDDLE_MS=$5 LEGION_FOLLOWER_MORE=$more \
    bash scripts/e2e/login-dispatch-follower.sh --case wave --baseline 411d3e33feb49c622ec6e179eda24139238fcd2c --sessions "$2" --rounds 1 --evidence-dir "$E/$n" >"$E/$n.log" 2>&1
  grep -aE '^(FOLLOWER .*"kind":"stop"|--- (PASS|FAIL):|FAIL|panic:|login-dispatch-follower:)|^[^ ]*\.go:[0-9]+:[0-9]+:|^    zz_follower_(stops|measure)_test\.go:[0-9]+: [^>]' "$E/$n.log" | cut -c1-900
  grep -q '^--- PASS: TestFollowerLoad' "$E/$n.log"; r=$?; echo "STOPS_${n}_EXIT $r"; [ "$r" = 0 ] || rc=1
  gzip -f "$E/$n.log" "$E/$n/driver.log"; shift 5
done
exit $rc
