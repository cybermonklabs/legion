#!/usr/bin/env bash
# launch-550e.sh <part>...: each part's Job at 550e12db, the next launched once the one before has its Job running; three tries each; waits for all.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); S=550e12db; J=$W/jobs/$S; read -r H T Q < $J/ids; r() { cat $J/$1.ref; }
go() { case $1 in
  outbox|cmd) "$LEGION_REMOTE_TEST" --ref $H --input "order45.py=$(r order45.py)" --input "plan45.json=$(r plan-$1.json)" --input "mut45.tar.gz=$(r mut45.tar.gz)" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/order-proof --out $W/logs/$S-$1.log --tail 200 --sh 'python3 "$RT_INPUTS/order45.py"';;
  roll) "$LEGION_REMOTE_TEST" --ref $H --input "roll-remote.sh=$(r roll-remote.sh)" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/tester-proof --out $W/logs/$S-roll.log --tail 90 --sh "bash \"\$RT_INPUTS/roll-remote.sh\" $H $Q";;
  label) "$LEGION_REMOTE_TEST" --ref $H --input "labels210.sh=$(r labels210.sh)" --class build-nosandbox-spot --cpus 8 --mem 20Gi --work-disk 64Gi --artifacts /work/tester-proof --out $W/logs/$S-label.log --tail 90 --sh "bash \"\$RT_INPUTS/labels210.sh\" $H $T $Q";; esac; }
for p in "$@"; do for try in 1 2 3; do l=$W/logs/$S-$p.log o=$W/logs/$S-$p.launch$try; rm -f $l; go $p > $o 2>&1 & P=$!
    for _ in $(seq 1 200); do kill -0 $P 2>/dev/null || break; [ "$(stat -c %s $l 2>/dev/null || echo 0)" -gt 400 ] && break; sleep 2; done
    if kill -0 $P 2>/dev/null; then echo "$(date -u +%T) $p running (try $try)"; break; fi
    if grep -q 'stored as' $l $o 2>/dev/null; then echo "$(date -u +%T) $p already ended"; break; fi
    echo "$(date -u +%T) $p try $try got no Job: $(cat $l $o 2>/dev/null | tail -3 | tr '\n' ' ' | cut -c1-400)"; done; done
wait; echo "$(date -u +%T) ALL ENDED"
for p in "$@"; do echo "== $p"; cat $W/logs/$S-$p.log $W/logs/$S-$p.launch? 2>/dev/null | grep -E '^(OK|BAD)|^      |ORDER JOB|tester: |base build|^roll |TWOBUILD|LABELS|stored as gs' | sort -u | cut -c1-420; done
