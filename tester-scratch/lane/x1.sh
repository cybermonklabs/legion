#!/usr/bin/env bash
# x1.sh <full head of #12926> <full main in it>: the whole round at that head: c-order's and c-burst's plans staged and started (start-p2.sh), and outbox's, cmd/dispatch's and roles' medium and large labels by name (lane part m1).
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 M=$2 S=${1:0:8}; J=$W/jobs/$S E=$W/lane/$S; mkdir -p $E/parts $E/logs $J; cd $W/trial
for _ in $(seq 1 40); do git cat-file -e $H 2>/dev/null && break; timeout 45 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 3; done
git grep -q 'streamConfigGeneration' $H -- packages/envoy/internal/bus/stream.go || exit 1
python3 - $H > $E/parts/m1.txt <<'PY'
import re,subprocess,sys
for d in('packages/envoy/internal/dispatch/outbox','packages/envoy/cmd/dispatch','packages/envoy/internal/roles'):
    s=subprocess.run(['git','show',f'{sys.argv[1]}:{d}/BUILD.bazel'],capture_output=True,text=True).stdout
    for m in re.finditer(r'^(go_test|go_test_part|go_tagged_test|with_tools_test|dispatch_build_test)\((.*?)^\)',s,re.M|re.S):
        f=lambda k:(re.search(rf'^    {k} = "?([^",\n]+)',m[2],re.M) or [0,''])[1]
        if f('name') and f('size')!='small':
            for i in range(1,int(f('shards') or 1)+1): print(f'//{d}:{f("name")}'+(f'_shard_{i}' if i>1 else ''))
PY
echo "medium and large: $(wc -l < $E/parts/m1.txt)"; python3 $W/stage-p2.py $H $M 70242d5045a51eb43d2fe4944e4918d496a1b4cf | grep -E '^(outbox|main|rest)|NOT PLACED|faults|NO #|STAGED' | sed 's/.*NOT PLACED/NOT PLACED/' | cut -c1-600
grep -q . $J/ids && touch $J/go $E/ready && echo "$(date -u +%T) staged and released"
