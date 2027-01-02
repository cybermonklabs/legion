#!/usr/bin/env bash
# usage: gated.sh <commit> <log name> <release> <label>...   launches when memory is free; launches again only if no Job was placed
D=/legion/scratch/tmp/fd-tester7; n=$2; [ -e "$D/w/hold-$2" ] && { echo "$2 held back: the head moves"; exit 0; }
for try in 1 2 3 4; do
  for i in $(seq 1 30); do [ "$(awk '/MemAvailable/{print $2}' /proc/meminfo)" -gt 2000000 ] && break; sleep 10; done
  bash $D/t/run.sh "$@" > "$D/$n.sum"
  grep -qa 'placed the Job' "$D/$n.out" && break
  echo "try $try of $n never reached the cluster: $(grep -a 'legion-remote-test: cannot' "$D/$n.out" | tail -1 | cut -c1-140)"; cp "$D/$n.out" "$D/$n.try$try.out"; sleep 30
done
cat "$D/$n.sum"
