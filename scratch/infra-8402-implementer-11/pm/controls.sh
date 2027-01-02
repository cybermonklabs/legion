set -u
B=$TMPDIR/pm/base; P=$B/packages/proof-editor; S=/legion/workspaces/cybermonklabs/legion/infra-8402.page-marks/packages/proof-editor
X=$B/node_modules/.bun/@milkdown+transformer@7.22.1/node_modules/@milkdown/transformer/lib/index.js
K=$(mktemp -d $TMPDIR/pm/keep.XXXX); cp -p $X $K/index.js; cp -p $P/src/hard-break-before-html.ts $P/src/lib-remark-directive-plugin.ts $K/
back() { cat $K/index.js > $X; cat $K/hard-break-before-html.ts > $P/src/hard-break-before-html.ts; cat $K/lib-remark-directive-plugin.ts > $P/src/lib-remark-directive-plugin.ts; }
trap back EXIT
cmp $P/src/mark-edge-spaces.ts $S/src/mark-edge-spaces.ts; cmp $P/src/typed-block-fence.ts $S/src/typed-block-fence.ts
T="src/tests/mark-edge-spaces.test.ts src/tests/linked-image.test.ts src/tests/typed-block-fence.test.ts"
F=$(cd $P && ls $T tests/mark-edge-spaces.test.ts tests/linked-image.test.ts tests/typed-block-fence.test.ts 2>/dev/null)
run() { echo "== $1"; for t in $F; do (cd $P && cmp -s $t $S/$t || echo "$t differs from the branch"; timeout 150 bun test $t > $K/out 2>&1; echo "$t exit $? $(grep -aE '^ *[0-9]+ (pass|fail)' $K/out | tr '\n' ' ')"); done; }
run "as it is"
python3 -I - $X <<'P'
import sys
p=sys.argv[1]; s=open(p).read(); a=' && !["strong", "emphasis", "delete", "link"].includes(element.type)'
assert s.count(a)==1; open(p,"w").write(s.replace(a,""))
P
run "without the patch of Milkdown"; back
python3 -I - $P/src/hard-break-before-html.ts $P/src/lib-remark-directive-plugin.ts <<'P'
import sys
p=sys.argv[1]; s=open(p).read(); a="  spellMarkEdges(node);\n"; assert s.count(a)==1; open(p,"w").write(s.replace(a,""))
p=sys.argv[2]; s=open(p).read(); a="typedBlocksToMarkdown()"; assert s.count(a)==1
open(p,"w").write(s.replace(a,"directiveToMarkdown()").replace('import { typedBlocksToMarkdown } from "./typed-block-fence.js";','import { directiveToMarkdown } from "mdast-util-directive";'))
P
run "without the pass over mark edges and the longer fence"; back
run "as it is again"
