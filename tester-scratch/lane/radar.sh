#!/usr/bin/env bash
# radar.sh <full head> <its main parent>: the approved open pull requests that share a file with #15475, each tried against that head with git merge-tree; prints those that conflict with us and not with main already.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 M=$2; cd "$LEGION_WORKSPACE"; : > $W/try/radar.json; c=
for i in 1 2 3 4 5 6; do timeout 25 legion gh api graphql -F query=@$W/try/radar.gql ${c:+-f c=$c} > $W/try/r.json 2>/dev/null || break; { cat $W/try/r.json; echo; } >> $W/try/radar.json; c=$(python3 -c "import json;p=json.load(open('$W/try/r.json'))['data']['search']['pageInfo'];print(p['endCursor'] if p['hasNextPage'] else '')"); [ -z "$c" ] && break; done
cd $W/trial; git diff --name-only $M $H | sort -u > $W/try/ours.txt
python3 - $W > $W/try/near.txt <<'PY'
import json,sys
W=sys.argv[1]; ours=set(open(W+'/try/ours.txt').read().split()); n=0
for l in open(W+'/try/radar.json'):
    if l.strip():
        for p in json.loads(l)['data']['search']['nodes']:
            n+=1; x={f['path'] for f in p['files']['nodes']}&ours-{'ARCHITECTURE.md','docs/site/src/content/docs/dispatch/envoy.md'}
            if (x or p['files']['totalCount']>100) and p['number'] not in(15475,12926): print(p['number'],p['updatedAt'][11:16],p['title'][:70].replace('\t',' '),sep='\t')
print(n,file=sys.stderr)
PY
ns=$(cut -f1 $W/try/near.txt); R=; for n in $ns; do R="$R +refs/pull/$n/head:refs/t/pr$n"; done; timeout 400 git fetch -q "$(cat $W/origin-url)" $R 2>&1 | tail -1
for n in $ns; do timeout 25 git merge-tree --write-tree --name-only refs/t/pr$n $H 2>/dev/null | grep CONFLICT | sed 's/.*conflict in //' | sort -u > $W/try/ca; timeout 25 git merge-tree --write-tree --name-only refs/t/pr$n $M 2>/dev/null | grep CONFLICT | sed 's/.*conflict in //' | sort -u > $W/try/cb; x=$(comm -23 $W/try/ca $W/try/cb | tr '\n' ' '); [ -n "$x" ] && echo "#$n $(grep "^$n" $W/try/near.txt | cut -f2,3 | tr '\t' ' ') | with us: $x$([ -s $W/try/cb ] && echo '| conflicts with main already')"; done; echo "tried $(echo $ns | wc -w)"; date -u +%T
