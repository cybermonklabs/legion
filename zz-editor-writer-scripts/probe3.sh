#!/usr/bin/env bash
# probe.sh <in.jsonl> <out-prefix> [page|headless]
set -euo pipefail
W=/legion/scratch/tmp/ew3
K=$TMPDIR/ew/kit
bun $K/write.ts $W ${3:-page} $1 $2.1
(cd /legion/workspaces/cybermonklabs/legion/infra-10563.editor-writer/packages/envoy/internal/dispatch/pmdoc && ZZ_IN=$2.1 ZZ_OUT=$2.2 $TMPDIR/ew/pmdoc.test -test.run '^TestZZProbe$' -test.timeout=0 > $2.log 2>&1) || tail -5 $2.log
bun $K/read-go-text.ts $W $2.2 $2.rows
