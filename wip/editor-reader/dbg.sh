#!/usr/bin/env bash
# dbg.sh <text>... : prints what item-spacing.ts takes in, writes and reads back, from a copy of the package's sources
set -euo pipefail
S=$TMPDIR/er/rt/packages/proof-editor D=$TMPDIR/er/dt; mkdir -p $D/packages/proof-editor
for f in $TMPDIR/er/rt/node_modules $TMPDIR/er/rt/packages/contracts $TMPDIR/er/rt/packages/design $TMPDIR/er/rt/packages/envoy; do t=$D/${f#$TMPDIR/er/rt/}; [ -e $t ] || ln -s $f $t; done
[ -e $D/packages/proof-editor/node_modules ] || ln -s $S/node_modules $D/packages/proof-editor/node_modules
cp -r $S/src $S/package.json $S/tsconfig.json $D/packages/proof-editor/
python3 - $D/packages/proof-editor/src/item-spacing.ts <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
a='  const [read, ...rest] = parse(writeBlock(block, "", undefined, false)).children ?? [];\n'
assert s.count(a)==1
s=s.replace(a,'''  const dbg = (b: any): any => [b.kind, b.node.spread, ...b.children.map(dbg)];
  console.log("IN  ", JSON.stringify(dbg(block)), "\\nTEXT", JSON.stringify(writeBlock(block, "", undefined, false)));
'''+a+'''  const dr = (b: any): any => [b.type, b.spread, ...(b.children ?? []).map(dr)];
  console.log("READ", rest.length, JSON.stringify(dr(read)));
''')
open(p,'w').write(s)
PY
bun $TMPDIR/er/work/one.ts $D "$@"
