#!/bin/bash
# shrun.sh <full sha> <script> <name> [<prefix line>]: one --sh run with Postgres
cd /legion/scratch/tmp/i10462/gh
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
O=../f/events/$3
"$LEGION_REMOTE_TEST" --ref $1 --out /legion/scratch/tmp/i10462/f/events/$3.log --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 32Gi --postgres-cpus 8 --postgres-mem ${PGMEM:-10Gi} --postgres-data-disk 64Gi --work-disk 64Gi --sh "$4
$(cat ../f/events/$2)" > $O.sum 2>&1
echo "exit $?"
tr '\r' '\n' < $O.log | grep -aE '^EV ' | cut -c1-600 | awk '!s[$0]++' | sed -n 1,200p
grep -ahoE '^OUT [A-Za-z0-9+/=]+' $O.log | sed 's/^OUT //' | base64 -d 2>/dev/null > $O.tgz 2>/dev/null; ls -la $O.tgz
