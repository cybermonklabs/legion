#!/usr/bin/env bash
# run.sh <full head>: starts the parts of <8 digits>/order one by one, while fewer than <8 digits>/slots of them run, a start at least every 32 s; ends when all have ended, a stop file is there, or the head moved.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1; S=${H:0:8}; L=$W/lane/$S; mkdir -p $L/logs
one() { local p=$1 a=() x; while read -r x; do a+=(--bazel "$x"); done < $L/parts/$p.txt
  "$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus 8 --mem 32Gi --work-disk 96Gi --test-disk $(cat $L/disk-$p 2>/dev/null || echo 12Gi) --deadline 10800 --expect-secs 3600 --title "INFRA-9586 #15475 ci's tests, part $p" --out $L/logs/$p.log --tail 60 "${a[@]}" > $L/logs/$p.launch 2>&1; echo "exit $? at $(date -u +%T)" >> $L/logs/$p.launch; }
running() { local n=0 f; for f in $L/logs/*.launch; do [ -e "$f" ] && ! tail -1 "$f" | grep -q '^exit ' && n=$((n+1)); done; echo $n; }
room() { local q n; q=$(timeout 15 kubectl -n builds get resourcequota --no-headers 2>/dev/null | grep -oE 'requests.storage: [0-9]+(Gi|Ti|Mi)?' | awk '{print $2}'); case $q in *Gi) q=${q%Gi};; *Ti) q=$((${q%Ti}*1024));; *) echo "no reading of the storage"; return 1;; esac
  n=$(timeout 15 kubectl -n builds get pods --field-selector=status.phase=Pending --no-headers 2>/dev/null | grep -c .); [ "$q" -le 7900 ] && [ "$n" -le 20 ] && { echo "$q GiB, $n pending"; return 0; }; echo "no room: $q GiB, $n pending"; return 1; }
while read -r p; do [ -e $L/logs/$p.launch ] && continue
  until [ "$(running)" -lt "$(cat $L/slots)" ]; do [ -e $L/stop8 ] && break; sleep 3; done
  [ -e $L/stop8 ] && { echo "$(date -u +%T) stopped before $p"; break; }
  until R=$(room < /dev/null); do echo "$(date -u +%T) $R" | tee -a $L/starts; [ -e $L/stop8 ] && break 2; sleep 30; done
  : > $L/logs/$p.launch; one $p < /dev/null & echo "$(date -u +%T) start $p, $(wc -l < $L/parts/$p.txt) tests; $R" | tee -a $L/starts; sleep 32; done < $L/order
wait; echo "$(date -u +%T) ALL ENDED"
