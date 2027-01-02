#!/usr/bin/env bash
# both.sh <before|now> <in.jsonl> <out.jsonl>: what the page and Go write for each document, each read by the page and by Go
set -euo pipefail
E=$TMPDIR/el; k=$1; [[ $k == now ]] && C=$E/tree || C=$E/tree-b
w=$(mktemp -d); trap 'rm -rf -- "$w"' EXIT
bun $E/probe/write.ts $C headless "$(realpath "$2")" $w/1
grep -v "\"err\":" $w/1 > $w/1k; mv $w/1k $w/1
python3 $E/s/uniq.py $w/1 $w/1u; mv $w/1u $w/1
(cd $E/tree/packages/envoy/internal/dispatch/pmdoc && ZZ_IN=$w/1 ZZ_OUT=$w/2 $E/probe-$k.test -test.run '^TestZZProbe$' -test.timeout=0 > $w/log 2>&1) || { tail -5 $w/log; exit 1; }
bun $E/probe/read-go-text.ts $C $w/2 "$3"
