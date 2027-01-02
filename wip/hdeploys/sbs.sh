#!/bin/bash
# sbs.sh <base sha> <head sha> <subject: deploys or acts> <name> <route>... : the two side-by-side runs on the cluster
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
D=/legion/scratch/tmp/i10462/f/hdeploys; base=$1 head=$2 subject=$3 name=$4; shift 4
tar=$(tar -C $D/sbs -cz $subject.json ${subject}_side_by_side_test.go unserve.py | base64 -w 1000)
routes=$(printf "'%s' " "$@")
cmd=$(python3 -I - "$D/sbs/pod.sh" "$tar" "$routes" "$subject" <<'PY'
import sys
t=open(sys.argv[1]).read()
print(t.replace('@TAR@',sys.argv[2]).replace('@ROUTES@',sys.argv[3]).replace('@SUBJECT@',sys.argv[4]))
PY
)
cd /legion/scratch/tmp/i10462/gh || exit 1
for i in $(seq 1 80); do git ls-remote https://github.com/cybermonklabs/legion "refs/heads/INFRA-10462/*" | grep -q $head && break; sleep 15; done
"$LEGION_REMOTE_TEST" --ref $head --second-ref $base --class build-nosandbox-spot --cpus 8 --mem 24Gi --postgres-mem 24Gi --postgres-cpus 4 --postgres-data-disk 48Gi --out $D/$name.log --artifacts /work/out/a --sh "$cmd" > $D/$name.sum 2>&1
echo "exit $?"; tr '\r' '\n' < $D/$name.log | grep -a '^EV' | cut -c1-400 | tail -90
grep -aoE 'gs://[^ ]+artifacts.tar.gz[^ ]*' $D/$name.log $D/$name.sum | sort -u | head -3
