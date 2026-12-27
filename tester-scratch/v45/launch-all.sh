#!/usr/bin/env bash
# launch-all.sh <full head sha> <part>...: starts each part's Job 20 s after the last, one try more where the launch itself ended before any Job log, and keeps each launch's whole output.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1; S=${H:0:8}; shift; mkdir -p $N/logs
for _ in $(seq 1 150); do [ -f $N/jobs/$S/READY ] && break; sleep 2; done; [ -f $N/jobs/$S/READY ] || { echo "never staged"; exit 1; }
for p in "$@"; do ( case $p in labels|twobuild) l=$N/logs/$p-$S.log;; *) l=$N/logs/order-$S-$p.log;; esac
  for try in 1 2; do bash $N/launch-head.sh $H $p > $N/logs/launch-$S-$p.$try.out 2>&1; c=$?; [ -s "$l" ] && break; echo "$p try $try ended $c with no Job log: $(tail -2 $N/logs/launch-$S-$p.$try.out | cut -c1-240)"; done; echo "$p ended $c") & sleep 20; done; wait
