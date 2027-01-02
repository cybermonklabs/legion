set -uo pipefail
mkdir -p /work/rows; cd /work/src 2>/dev/null || true; R=$(git rev-parse --show-toplevel 2>/dev/null || pwd); cd $R
/work/bin/rt-npm-cache bun install --frozen-lockfile >/work/rows/install.log 2>&1; echo "== install exit $?"
P=packages/proof-editor; X=$(ls $R/node_modules/.bun/@milkdown+transformer@7.22.1*/node_modules/@milkdown/transformer/lib/index.js | head -1); K=$(mktemp -d)
cp $X $K/index.js; cp $P/src/mark-edge-spaces.ts $P/src/lib-remark-directive-plugin.ts $K/
back() { rm -f $X; cp $K/index.js $X; cp $K/mark-edge-spaces.ts $K/lib-remark-directive-plugin.ts $P/src/; }
swap() { bun -e 'const [p,a,b]=process.argv.slice(1); const s=await Bun.file(p).text(); if (s.split(a).length!==2) { console.log("NOT FOUND",p); process.exit(1); } await Bun.file(p+".new").write(s.replace(a,()=>b)); require("node:fs").renameSync(p+".new",p);' "$@"; }
F=$(cd $P && find src tests -name 'mark-edge-spaces.test.ts' -o -name 'linked-image.test.ts' -o -name 'typed-block-fence.test.ts')
run() { echo "== $1"; for t in $F; do (cd $P && bun test $t --timeout 47000) >"/work/rows/${1// /-}-$(basename $t).log" 2>&1; local c=$?; echo "== $(basename $t) exit $c: $(grep -aE '^ *[0-9]+ (pass|fail)' "/work/rows/${1// /-}-$(basename $t).log" | tr '\n' ' ')"; done; }
run "as it is"
swap $X ' && !["strong", "emphasis", "delete", "link"].includes(element.type)' '' && run "without the patch"; back
swap $P/src/mark-edge-spaces.ts '  spellMarkEdges(root, { signOf, spellsLettersBesideSigns, edgedTexts });' '' && run "without the pass over edges"; back
swap $P/src/lib-remark-directive-plugin.ts 'typedBlocksToMarkdown()' 'directiveToMarkdown()' && swap $P/src/lib-remark-directive-plugin.ts 'import { typedBlocksToMarkdown } from "./typed-block-fence.js";' 'import { directiveToMarkdown } from "mdast-util-directive";' && run "without the longer fence"; back
swap $P/src/mark-edge-spaces.ts '    moveEverySpaceOut(parent);' '' && run "without the spaces outside where nothing is spelled"; back
swap $P/src/mark-edge-spaces.ts '    if (isOneLine) dropUnwrittenBreaks(within, parent);' '' && run "without leaving out the break"; back
swap $P/src/mark-edge-spaces.ts '    joinMarksOfOneSign(within, signOf);' '' && run "without joining marks of one sign"; back
swap $P/src/mark-edge-spaces.ts 'strong.peek !== undefined' 'false' && run "without the letter of the server engine"; back
run "as it is again"
(cd "$RT_SECOND_ROOT" && /work/bin/rt-npm-cache bun install --frozen-lockfile >/work/rows/install-2.log 2>&1; cp $R/$P/tests/mark-edge-spaces.test.ts $P/tests/; cd $P; bun test --timeout 47000 tests/mark-edge-spaces.test.ts > /work/rows/new-tests-before.log 2>&1; echo "== the new tests at $(git rev-parse --short HEAD) exit $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' /work/rows/new-tests-before.log | cut -c1-200)
git status --short | head
