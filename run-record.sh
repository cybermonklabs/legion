#!/usr/bin/env bash
# run-record.sh <pushed commit> <n>: records the five rows at it; the log is record<n>.log, the launcher's words record<n>.out.
cd /legion/scratch/tmp/impl-9354 || exit 1
R=$1 N=$2 W=ap2.z0Oz
URGENT=1 ./slot.sh $W/record$N.out ./launcher/legion-remote-test.sh --ref "$R" --sh "$(cat $W/record.sh)" --browser --class build-nosandbox-spot --cpus 16 --mem 48Gi --work-disk 60Gi --title "INFRA-9354: the pages say when nobody can tell whether an agent runs, record $N" --out $W/record$N.log > $W/record$N.out 2>&1
echo "record $N exit $?"
grep -aoE 'run 202[0-9][0-9TZ]+-[0-9a-f]{12}-[0-9a-f]+' $W/record$N.out | sort -u | head -1
grep -a 'recorded, exit\|passed\|failed\|  ✓\|  ✘\|  ok\|  x \|servers built\|installed$' $W/record$N.log | cut -c1-220 | head -40
