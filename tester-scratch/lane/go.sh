#!/usr/bin/env bash
# go.sh <full head> <directory of ci's list at it> <parts beside the first> <full main in it> <label of the import rule>: cuts the list, stages c-stream and the last job, checks the sizes, and writes the file ready. It starts nothing.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1 O=${2%/} N=$3 M=$4 R=$5; S=${H:0:8}; D=$L/$S; cd $W/trial
for _ in 1 2 3 4 5 6; do git cat-file -e $H^{commit} 2>/dev/null && break; timeout 30 git fetch -q "$(cat $W/origin-url)" $H 2>/dev/null || sleep 2; done; git merge-base --is-ancestor $M $H
grep -qxF "$R" $O/tests.txt; sed "s#//packages/envoy/internal/textcheck:textcheck_orbit_imports_test#$R#" $L/prep4.py > $L/prep-$S.py; grep -c "$R" $L/prep-$S.py
timeout 60 python3 $L/prep-$S.py $H $O $N | grep -E '^(accounted|parts|first|list)' | cut -c1-330
python3 - $D <<'PY'
import glob,os,sys
D=sys.argv[1]; r=lambda f:[x.strip() for x in open(f) if x.strip()]; al=set(r(D+'/exclusive.txt')); P={}
for f in sorted(glob.glob(D+'/parts/*.txt')):
    v=r(f); P[os.path.basename(f)[:2]]=(len(v),sum(x in al for x in v),round((3500+3*sum(map(len,v))+69.1*len(v))/1000)); assert P[os.path.basename(f)[:2]][2]<128
print('part: tests, alone, KB',P)
a=open(D+'/gh1.txt').read().split(); G={'gh1':[x for x in a if 'daemon/internal/agentsession' in x],'gh3':[x for x in a if 'testdata/wrapped' in x or 'pi-legion' in x],'gh2':[x for x in a if x in('//packages/dispatch:e2e_chromium_bus','//packages/dispatch:e2e_embedder','//scripts:dispatch_compose_credential_live_test','//packages/envoy/natslayout:natslayout_conforacle_test')]}
s={x for v in G.values() for x in v}; G['gh4']=[x for x in a if x not in s]; assert sorted(x for v in G.values() for x in v)==sorted(a)
for k,v in G.items(): open(f'{D}/{k}.lst','w').write(' '.join(v))
print('GitHub',{k:len(v) for k,v in G.items()},G['gh4'])
PY
echo 12 > $D/slots; : > $D/seen-red; sed -i "s#//packages/envoy/internal/textcheck:textcheck_orbit_imports_test#$R#g" $W/dr/labelsall.sh; grep -c "$R" $W/dr/labelsall.sh
python3 $W/stage-cs.py $H $M | tail -1; git diff --quiet cba315ef83b $H -- packages/envoy/internal/bus && echo 'bus: same tree as cba315ef' || echo 'bus: differs from cba315ef'
touch $D/ready; echo READY $S
