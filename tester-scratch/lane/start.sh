#!/usr/bin/env bash
# start.sh <full head>: one Job for each parts/<nn>.txt, a start every 32 s, only while the branch stands at the head and no stop file is there; follows them all.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1; S=${H:0:8}; L=$W/lane/$S; mkdir -p $L/logs
one() { local p=$1 a=() x sz=(--cpus 16 --mem 48Gi --work-disk 160Gi --test-disk 32Gi --deadline 10800); while read -r x; do a+=(--bazel "$x"); done < $L/parts/$p.txt
  "$LEGION_REMOTE_TEST" --ref $H "${sz[@]}" --expect-secs 3600 --title "INFRA-9586 #12926 ci selection part $p" --out $L/logs/$p.log --tail 60 "${a[@]}" > $L/logs/$p.launch 2>&1; echo "exit $?" >> $L/logs/$p.launch; }
for f in $L/parts/*.txt; do p=$(basename $f .txt); [ -e $L/stop ] && { echo "stopped before $p"; break; }; [ -e $L/logs/$p.launch ] && continue
  one $p & echo "$(date -u +%T) start $p $(wc -l < $f) labels"; sleep 32; done
wait; echo "$(date -u +%T) ALL ENDED"
