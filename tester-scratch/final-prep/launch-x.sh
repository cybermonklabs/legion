#!/usr/bin/env bash
# launch-x.sh <8 digits> <part>: one part of the round staged in jobs/<8 digits>, from the current launcher (no R2), on whichever worker has room: its inputs come from this tester's scratch branch at the commit in jobs/<8 digits>/inputs.sha, not by --input, which would hold the Job on dispatch.
set -uo pipefail
export LEGION_REMOTE_TEST=/opt/legion-remote-test/legion-remote-test.sh LEGION_REMOTE_TEST_SRC_BUNDLE=off
W=/legion/scratch/tmp/infra9586-tester-next-XAoNBp; S=$1 p=$2 J=$W/jobs/$1; read -r H T Q O < $J/ids; I=$(cat $J/inputs.sha); l=$W/logs/$S-$p.log; o=$W/logs/$S-$p.launch
get="set -euo pipefail; mkdir -p /work/tmp/in; git init -q /work/tmp/inrepo; git -C /work/tmp/inrepo fetch -q --depth 1 https://github.com/cybermonklabs/legion $I; git -C /work/tmp/inrepo archive FETCH_HEAD:tester-scratch/round/$S | tar x -C /work/tmp/in; (cd /work/tmp/in; sha256sum -c --quiet SHA256SUMS); export RT_INPUTS=/work/tmp/in; "
x=(--cpus 8 --mem 24Gi --work-disk 60Gi) a=/work/tester-proof
case $p in
  outbox) x+=(--shm 4Gi); a=/work/order-proof; c='cp $RT_INPUTS/plan-outbox.json $RT_INPUTS/plan45.json; mkdir -p /dev/shm/nats; TEST_TMPDIR=/dev/shm/nats python3 $RT_INPUTS/order45.py';;
  main|rest|remainder|ctl[0-9]) a=/work/order-proof; c="cp \$RT_INPUTS/plan-$p.json \$RT_INPUTS/plan45.json; python3 \$RT_INPUTS/order45.py";;
  mem) x+=(--shm 4Gi); c="cp \$RT_INPUTS/plan-outbox.json \$RT_INPUTS/plan45.json; bash \$RT_INPUTS/mem-remote.sh $H $O 20 5 3";;
  labels) c="bash \$RT_INPUTS/labelsall.sh $H $T $Q";;
  roll) c="bash \$RT_INPUTS/roll2-remote.sh $H $Q";;
  *) exit 64;; esac
for i in 1 2 3 4 5; do [ -e $J/stop ] && exit 0; echo "$(date -u +%T) start $p try $i" >> $J/starts-x; rm -f $l
"$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot "${x[@]}" --artifacts $a --small-artifacts --title "INFRA-9586 #12926 $p" --out $l --tail 200 --sh "$get$c" ${DRY:+--dry-run} > $o 2>&1; rc=$?; echo "exit $rc at $(date -u +%T)" >> $o; [ -n "${DRY:-}" ] && { tail -12 $o; exit; }
grep -aqE 'ORDER JOB DONE|MEM DONE|LABELS|ROLL.*DONE|^roll ' $l && break; [ $rc = 70 ] || break; cp $o $o.failed$i; sleep 4; done
echo "== $p exit $rc"; cat $l $o 2>/dev/null | grep -aE '^(OK|BAD)|ORDER JOB|tester: |^roll |TWOBUILD|LABELS|MEM DONE|^(alone|group|control) |stored as gs' | sort -u | cut -c1-420
