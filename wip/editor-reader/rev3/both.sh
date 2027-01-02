#!/usr/bin/env bash
# both.sh <name>...: the reviewer's tools/<name>.jsonl through the editor at the head, then through Go, into ./out; the base's rows are the reviewer's, or made here
set -euo pipefail
O=$TMPDIR/er/work/rev3/out; R=/legion/scratch/tmp/rev3; W=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader
for n in "$@"; do
  for s in base head; do
    [ $s = base ] && [ -s $R/$n.base ] && { cp $R/$n.base $O/$n.base; continue; }
    c=$R/base; [ $s = head ] && c=$W
    bun $R/probe/repair-probe/write.ts $c headless $R/tools/$n.jsonl $O/$n.$s.1
    (cd $W/packages/envoy/internal/dispatch/pmdoc && ZZ_IN=$O/$n.$s.1 ZZ_OUT=$O/$n.$s $R/pmdoc.test -test.run '^TestZZProbe$' -test.timeout=0 > $O/$n.$s.log 2>&1) || { tail -5 $O/$n.$s.log; exit 1; }
  done
  echo "== $n"; python3 -I compare.py $O/$n.head $O/$n.base 12 | cut -c1-420
done
