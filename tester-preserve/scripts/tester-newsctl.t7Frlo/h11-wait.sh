#!/bin/bash
# Wait until each of my 15 Jobs at dcd5cb50 has a terminal condition; print each Job's state then.
K="kubectl --kubeconfig /legion/scratch/tmp/tester-newsctl.t7Frlo/manager-kubeconfig -n builds"
names=$(awk '{print $2}' /legion/scratch/tmp/tester-newsctl.t7Frlo/h11-jobs.txt)
while :; do
  left=0
  for n in $names; do
    c=$($K get job $n -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}' 2>/dev/null)
    case "$c" in *Complete=True*|*Failed=True*) ;; *) left=$((left+1));; esac
  done
  [ $left -eq 0 ] && break
  sleep 300
done
for n in $names; do echo "$n $($K get job $n -o jsonpath='{.status.succeeded} {.status.failed} {range .status.conditions[*]}{.type}={.status} {end}')"; done
