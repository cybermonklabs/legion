#!/usr/bin/env bash
# gopos.sh <head> <part name> <suffix>: pos/<name>.tsv on the build service.
G=$(cd "$(dirname "$0")" && pwd); H=$1; k=$2; x=$3; t=$(mktemp -d); cp $G/posjob.sh $t/; cp $G/pos/$k.tsv $t/part
D=$(tar -C $t -cz . | base64 -w0); rm -rf $t
cd /legion/workspaces/cybermonklabs/legion/infra-9586
"$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox --cpus 8 --mem 24Gi --work-disk 60Gi --shm 2Gi --artifacts /work/tester-proof --small-artifacts --title "INFRA-9586 cases $k$x" --out $G/logs/pos-$k$x.log --tail 40 --sh "mkdir -p /work/tmp/pos; printf %s $D | base64 -d | tar xz -C /work/tmp/pos; bash /work/tmp/pos/posjob.sh" > $G/logs/pos-$k$x.launch 2>&1; echo "pos-$k$x exit $?"
