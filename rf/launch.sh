#!/usr/bin/env bash
# usage: launch.sh <commit> <log name> <case>...
D=/legion/scratch/tmp/fd-tester7; c=$1 n=$2; shift 2; unset GIT_DIR GIT_INDEX_FILE; cd /legion/workspaces/cybermonklabs/legion/infra-10507
for try in 1 2 3 4; do
  for i in $(seq 1 60); do [ "$(awk '/MemAvailable/{print $2}' /proc/meminfo)" -gt 4000000 ] && break; sleep 10; done
  "$LEGION_REMOTE_TEST" --ref "$c" --out "$D/$n.log" --cpus 8 --mem 20Gi --postgres-cpus 4 --work-disk 64Gi --script scripts/zz-tester/everyposition.sh "$@" > "$D/$n.out" 2>&1; echo "$n exit $?" | tee -a "$D/$n.out"
  grep -qa 'placed the Job' "$D/$n.out" && break
  echo "try $try of $n never reached the cluster: $(grep -a 'legion-remote-test: ' "$D/$n.out" | tail -1 | cut -c1-240)"; sleep 20
done
grep -a 'run-record' "$D/$n.out" | tail -1 | cut -c1-200
tr -d '\026' < "$D/$n.log" | grep -aE '^===|STATIC|RIG|POSITION|WINDOW|REPAIRED|CONTROL|control|OBSERVED|FUNCTIONS|--- |NOT BUILT|\.go:[0-9]+:' | cut -c1-500 | head -90
