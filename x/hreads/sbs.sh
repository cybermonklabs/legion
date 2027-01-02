#!/bin/bash
# sbs.sh <base sha> <head sha> <subject> <name> <route>... : the two side-by-side runs on the cluster
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
D=/legion/scratch/tmp/i10462/x/hreads; base=$1 head=$2 subject=$3 name=$4; shift 4
tar=$(tar -C $D/sbs -cz $(cd $D/sbs && ls $subject.json ${subject}_side_by_side_test.go ${subject}-huma.py ${subject}-huma.json unserve.py 2>/dev/null) | base64 -w 1000)
routes=$(printf "'%s' " "$@")
cmd=$(python3 -I - "$D/sbs/pod.sh" "$tar" "$routes" "$subject" "${NARROW:-}" <<'PY'
import sys
t=open(sys.argv[1]).read()
print(t.replace('@TAR@',sys.argv[2]).replace('@ROUTES@',sys.argv[3]).replace('@SUBJECT@',sys.argv[4]).replace('@NARROW@',sys.argv[5]))
PY
)
cd /legion/scratch/tmp/i10462/gh || exit 1
"$LEGION_REMOTE_TEST" --ref $head --second-ref $base --class build-nosandbox-spot --cpus 16 --cpu-request 8 --mem 32Gi --postgres-cpus 8 --postgres-mem ${PGMEM:-40Gi} --postgres-data-disk 64Gi --work-disk 64Gi --out $D/$name.log --artifacts /work/out/a --sh "$cmd" > $D/$name.sum 2>&1
echo "exit $?"; tr '\r' '\n' < $D/$name.log | grep -a '^EV' | cut -c1-400 | tail -90
grep -aoE 'gs://[^ ]+artifacts.tar.gz[^ ]*' $D/$name.log $D/$name.sum | sort -u | head -3
