#!/usr/bin/env bash
# w2.sh <in.jsonl> <source dir> <tag>: the page's text of each document, and what the local Go reader makes of it
set -euo pipefail; cd /legion/scratch/tmp/el; d=jr/co-$2; mkdir -p $d/packages/proof-editor; ln -sfn $PWD/tree/packages/envoy $d/packages/envoy
for f in tree/packages/proof-editor/{node_modules,package.json,tsconfig.json}; do ln -sfn $PWD/$f $d/packages/proof-editor/; done; ln -sfn $PWD/tree/node_modules $d/node_modules; ln -sfn $PWD/tree/packages/proof-editor/$2 $d/packages/proof-editor/src
bun --smol probe/write.ts $PWD/$d headless $1 jr/$3.w; grep '"err":' jr/$3.w > jr/$3.err || true; grep -v '"err":' jr/$3.w > jr/$3.in
ZZ_IN=$PWD/jr/$3.in ZZ_OUT=$PWD/jr/$3.go ./pmdoc.test -test.run '^TestZZProbe$' -test.timeout=0 > jr/$3.log 2>&1; echo "$3: $(wc -l < jr/$3.in) written, $(wc -l < jr/$3.err) refused by the page"
