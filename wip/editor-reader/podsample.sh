#!/usr/bin/env bash
# podsample.sh : the sample in page mode in the pod, head then base, three parts at a time
cd $TMPDIR/er/work
export PROBE_BINARY=$PWD/pmdoc.test
H=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader B=$(realpath ../red)
for p in smp/in.*; do n=${p##*.}; [ -s smp/head.$n ] || echo "$H $p smp/head.$n"; done > smp.list
for p in smp/in.*; do n=${p##*.}; [ -s smp/base.$n ] || echo "$B $p smp/base.$n"; done >> smp.list
xargs -P 3 -L 1 bash -c 'bash x/run.sh "$0" page "$1" "$2" || echo "failed $0 $1"' < smp.list
ls smp/head.* | wc -l; ls smp/base.* | wc -l
cat smp/head.* > sh.jsonl; cat smp/base.* > sb.jsonl; wc -l sh.jsonl sb.jsonl
echo "== base"; python3 x/judge.py sb.jsonl | tail -25
echo "== head against base"; python3 x/judge.py sh.jsonl sb.jsonl > sj.txt; grep "^changed:\|^stored at" sj.txt | head -40; grep -v "^changed:\|^stored at" sj.txt
