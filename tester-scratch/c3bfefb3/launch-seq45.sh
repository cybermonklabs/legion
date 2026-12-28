#!/usr/bin/env bash
# launch-seq.sh <full head sha> <part>...: launches each part's Job once the part before it has its Job running, so one gcloud runs at a time; tries a launch that got no Job up to three times; waits for all.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1; S=${H:0:8}; shift
for p in "$@"; do case $p in labels|twobuild) l=$N/logs/$p-$S.log;; *) l=$N/logs/order-$S-$p.log;; esac
  for try in 1 2 3; do rm -f "$l"; o=$N/logs/launch-$S-$p.$try.out; bash $N/launch-head45.sh $H $p > "$o" 2>&1 & P=$!
    for _ in $(seq 1 200); do kill -0 $P 2>/dev/null || break; [ "$(stat -c %s "$l" 2>/dev/null || echo 0)" -gt 400 ] && break; sleep 2; done
    if kill -0 $P 2>/dev/null; then echo "$(date -u +%T) $p running (try $try)"; break; fi
    if grep -q 'stored as' "$l" "$o" 2>/dev/null; then echo "$(date -u +%T) $p already ended"; break; fi
    echo "$(date -u +%T) $p try $try got no Job: $(cat "$l" "$o" 2>/dev/null | tail -2 | tr '\n' ' ' | cut -c1-260)"; done; done
wait; echo "$(date -u +%T) ALL ENDED"
