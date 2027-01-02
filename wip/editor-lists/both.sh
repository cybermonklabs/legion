#!/usr/bin/env bash
# both.sh <before|now> <in.jsonl> <out.jsonl>: what the page and Go write for each document, each read by the page and by Go; 1,000 documents at a time, to spare the pod's memory
set -euo pipefail
E=/legion/scratch/tmp/el; k=$1; [[ $k == now ]] && C=$E/tree || C=$E/tree-b
w=$(mktemp -d); trap 'rm -rf -- "$w"' EXIT
split -l 1000 -d -a 3 "$2" $w/in.; : > $w/all
for p in $w/in.*; do
  bun $E/probe/write.ts $C headless $p $w/1
  grep -v "\"err\":" $w/1 > $w/1k || true; mv $w/1k $w/1
  python3 $E/s/uniq.py $w/1 $w/1u 2>/dev/null; mv $w/1u $w/1
  (cd $E/tree/packages/envoy/internal/dispatch/pmdoc && ZZ_IN=$w/1 ZZ_OUT=$w/2 $E/probe-$k.test -test.run '^TestZZProbe$' -test.timeout=0 > $w/log 2>&1) || { sed -n 1,5p $w/log; exit 1; }
  bun $E/probe/read-go-text.ts $C $w/2 $w/3; cat $w/3 >> $w/all
done
mv $w/all "$3"
