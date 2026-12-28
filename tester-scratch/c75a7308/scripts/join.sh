#!/usr/bin/env bash
# join.sh <full join head> <last tested head> <main before the other pull request> <main side of the join>: plans, planted faults and inputs of the round at a join, uploaded.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 L=$2 A=$3 B=$4; S=${H:0:8}; J=$W/jobs/$S; D=$W/mut-$S; mkdir -p $J; rm -rf $D; mkdir -p $D; cd $W/trial
git checkout -q --detach $H; [ -z "$(git status --short)" ]
python3 $W/scratch/tester-scratch/0fcddb6c/scripts/mk45.py $W/trial/packages/envoy $D | tail -1
python3 $W/scratch/tester-scratch/0fcddb6c/scripts/mkplan45.py $W/trial $B $J/plan45.json 2>&1 | grep -vE '^same' | tail -4 | cut -c1-200
python3 $W/ctlhit.py $L $H $J/plan45.json $D | tee $J/ctlhit.txt | tail -8 | cut -c1-260
python3 - $W $J $D $H <<'PY'
import ast,json,os,re,subprocess,sys
W,J,D,H=sys.argv[1:]
f='cmd/dispatch/startup_outbox.go'; s=open(f'{W}/trial/packages/envoy/{f}').read()
a='deps.Publisher, deps.KeptLanes, deps.LaneWindow = replyPath, replyPath, startup.outboxLaneWindow'
assert s.count(a)==1; s=s.replace(a,a.replace('replyPath, replyPath,','replyPath, startup.natsClient,'))
os.makedirs(f'{D}/j01/'+os.path.dirname(f),exist_ok=True); open(f'{D}/j01/{f}','w').write(s); json.dump({'files':[f]},open(f'{D}/j01/files.json','w'))
hit=ast.literal_eval(re.search(r'to run again: (\[.*?\])',open(J+'/ctlhit.txt').read())[1]); p=json.load(open(J+'/plan45.json')); cs=[c for c in p['controls'] if c['label'] in hit]; assert len(cs)==len(hit),(hit,[c['label'] for c in cs])
cs.append(dict(label='j01',pkg='cmd/dispatch',roots=['TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut'],args=['-timeout','300s'],mutant='j01'))
t=subprocess.run(['git','-C',W+'/trial','rev-parse',H+'^{tree}'],capture_output=True,text=True,check=True).stdout.strip()
json.dump(dict(head=H,tree=t,positive=[],controls=cs),open(J+'/plan-joinctl.json','w'),indent=1); print('controls to run:',[c['label'] for c in cs])
open(J+'/mutants.txt','w').write('\n'.join(sorted({c['mutant'] for c in cs}))+'\n')
PY
tar czf $J/mutjoin.tar.gz -C $D -T $J/mutants.txt; rm -f $J/plan45.json.ref; mv $J/plan45.json $W/plan45-$S.json
python3 $W/newtests.py $H $A $B $J/plan-new.json | grep -E 'untagged|gone' | cut -c1-200
python3 - $W $J <<'PY'
import json,sys
W,J=sys.argv[1:]; n=json.load(open(J+'/plan-new.json')); e=json.load(open(W+'/plan-edited-try.json'))['positive']
e.append(dict(label='edited-gcp',pkg='gcp',sub='infra',args=['-timeout','900s'],roots=['TestDispatchAppAndListenerAgreeOnNats']))
n['positive']+=e; json.dump(n,open(J+'/plan-new.json','w'),indent=1); print('new and edited rows:',[(x['label'],len(x['roots'])) for x in n['positive']])
PY
python3 $W/stage.py $H dfae02ac6488256fe42a137ba20f88fa6328e273 $B ${5:-} | cut -c1-330 | grep -vE 'missing \[\]$'
cat $J/ids; ls $J/*.ref | wc -l
