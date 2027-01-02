#!/bin/bash
# cases.sh <name>: the two-build cases of a run, its older build, its skips and its migration counts
cd /legion/scratch/tmp/rq; n=$1; D=$(mktemp -d /legion/scratch/tmp/rq/art$n.XXXX)
U=$(grep -ohE 'gs://[^ )"]*artifacts\.tar\.gz' $n.log $n.out | sort -u | head -1)
timeout 280 gcloud storage cp "$U" $D/w.tgz >/dev/null 2>&1; tar -xzf $D/w.tgz -C $D --wildcards '*test.log' '*postgres-*.log'
python3 -I readshards.py $D | python3 -I -c "
import sys,re,collections
c=collections.Counter(); s=set()
for l in sys.stdin:
    m=re.match(r\"\('(\d+)', '(\w+)', '([^']+)'\",l)
    if m: c[(m[3],m[2])]+=1
    elif 'skips' in l or l.startswith('{'): print(l.strip()[:200])
for (n,r),k in sorted(c.items()): print(r,k,n)"
python3 -I warn.py $D | grep -oE 'WARNING:.*' | sort | uniq -c | cut -c1-230
echo "older build:"; grep -aoE 'Building Dispatch at [0-9a-f]{40} for //packages/envoy/scripts:\S+' $n.log | sort | uniq -c; grep -rhoE 'the previous build \([0-9a-f]{12}\)' $D --include=test.log | sort | uniq -c
