#!/usr/bin/env bash
# run-E.sh <full head> <title>: starts each part that has no Job yet, or whose start ended before a Job was submitted (exit 70, at most four tries), while fewer than slots run and fewer than three prepare; 8 CPUs, 16 for a part named in <8 digits>/big. Ends when all have ended, stopE is there, or nothing is left.
set -uo pipefail
# the Job fetches the public repository itself, so this pod prepares no source
export LEGION_REMOTE_TEST_SRC_BUNDLE=off
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1; S=${H:0:8}; L=$W/lane/$S; mkdir -p $L/logs
one() { local p=$1 a=() x c=8 m=32Gi; grep -qx "$p" $L/big 2>/dev/null && { c=16; m=48Gi; }; while read -r x; do a+=(--bazel "$x"); done < $L/parts/$p.txt
  "$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus $c --mem $m --work-disk 160Gi --test-disk 16Gi --deadline 10800 --expect-secs 3600 --title "$2, part $p" --out $L/logs/$p.log --tail 60 "${a[@]}" > $L/logs/$p.launch 2>&1; echo "exit $? at $(date -u +%T)" >> $L/logs/$p.launch; }
last() { tail -1 $L/logs/$1.launch 2>/dev/null; }
running() { local n=0 f; for f in $L/logs/*.launch; do [ -e "$f" ] && ! tail -1 "$f" | grep -q '^exit ' && n=$((n+1)); done; echo $n; }
preparing() { local n=0 f; for f in $L/logs/*.launch; do [ -e "$f" ] && ! grep -qE 'placed the Job|attempt [0-9]+: pod|admitted|^exit ' "$f" && n=$((n+1)); done; echo $n; }
room() { local q n; q=$(timeout 25 kubectl -n builds get resourcequota --no-headers 2>/dev/null | grep -oE 'requests.storage: [0-9]+(Gi|Ti)' | awk '{print $2}'); case $q in *Gi) q=${q%Gi};; *Ti) q=$((${q%Ti}*1024));; *) echo "no reading of the storage"; return 1;; esac
  n=$(timeout 25 kubectl -n builds get pods --field-selector=status.phase=Pending --no-headers 2>/dev/null | grep -c .); [ "$q" -le 7900 ] && [ "$n" -le 20 ] && { echo "$q GiB, $n pending"; return 0; }; echo "no room: $q GiB, $n pending"; return 1; }
next() { local p; while read -r p; do [ -e $L/logs/$p.launch ] || { echo $p; return; }; last $p | grep -qE '^exit (70|143)' && ! grep -q 'attempt [0-9]*: pod' $L/logs/$p.launch && [ "$(ls $L/logs/$p.launch.* 2>/dev/null | wc -l)" -lt 4 ] && { echo $p; return; }; done < $L/order; }
while :; do [ -e $L/stopE ] && break; p=$(next); if [ -z "$p" ]; then [ "$(running)" = 0 ] && break; sleep 5; continue; fi
  if [ "$(running)" -ge "$(cat $L/slots)" ] || [ "$(preparing)" -ge 3 ]; then sleep 3; continue; fi
  R=$(room < /dev/null) || { echo "$(date -u +%T) $R" >> $L/starts; sleep 20; continue; }
  [ -e $L/logs/$p.launch ] && mv $L/logs/$p.launch $L/logs/$p.launch.$(date -u +%H%M%S); : > $L/logs/$p.launch; one $p "$2" < /dev/null & echo "$(date -u +%T) start $p, $(wc -l < $L/parts/$p.txt) tests; $R" | tee -a $L/starts; sleep 32; done
wait; echo "$(date -u +%T) ALL ENDED"
