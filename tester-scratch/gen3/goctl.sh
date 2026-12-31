#!/usr/bin/env bash
# goctl.sh <head> <part name> <suffix>: parts/<name>.tsv on the build service.
G=$(cd "$(dirname "$0")" && pwd); H=$1; k=$2; x=$3; t=$(mktemp -d); cp $G/ctljob.sh $t/; cp $G/parts/$k.tsv $t/part
python3 - $G/parts/$k.tsv > $t/heads <<'P'
import sys,re
d={}
for l in open(sys.argv[1]):
    f=l.rstrip('\n').split('\t')
    if len(f)>3: d.setdefault(f[2],[]).extend(x for x in f[3][2:-2].split('|') if x not in d.get(f[2],[]))
for p,t in d.items(): print(p+'\t^('+'|'.join(dict.fromkeys(t))+')$')
P
for l in $(cut -f1 $t/part); do cp $G/ctl/$l.patch $t/; done; D=$(tar -C $t -cz . | base64 -w0); rm -rf $t
cd /legion/workspaces/cybermonklabs/legion/infra-9586
"$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox --cpus 8 --mem 24Gi --work-disk 60Gi --shm 2Gi --artifacts /work/tester-proof --small-artifacts --title "INFRA-9586 controls $k$x" --out $G/logs/ctl-$k$x.log --tail 40 --sh "mkdir -p /work/tmp/ctl; printf %s $D | base64 -d | tar xz -C /work/tmp/ctl; COUNT=${COUNT:-1} bash /work/tmp/ctl/ctljob.sh" > $G/logs/ctl-$k$x.launch 2>&1; echo "ctl-$k$x exit $?"
