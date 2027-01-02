set -uo pipefail
mkdir -p /work/proof /work/tmp; export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin; P=/work/proof
step() { n=$1; shift; "$@" > $P/$n.log 2>&1; rc=$?; echo "== $n rc=$rc"; return $rc; }
step install /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
step gen-api bun packages/contracts/scripts/gen-api.ts
F=$(git diff --name-only 7afa4bbe1002 HEAD | grep -E '\.(ts|tsx)$' | grep -v '^scratch/')
step biome bunx biome check $F || tail -60 $P/biome.log
(cd packages/dispatch && step contracts bun run build:contracts)
(cd packages/proof-editor && step types-editor bun run typecheck) || tail -20 $P/types-editor.log
(cd packages/dispatch && step types-web bun run typecheck) || tail -20 $P/types-web.log
(cd packages/proof-editor && step unit-editor bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/lost-words.test.ts tests/put-back.test.ts tests/pending-sync.test.ts tests/connection-reports.test.ts) || grep -a '^(fail)' $P/unit-editor.log
(cd packages/dispatch && step unit-web bun run test:web web/src/features/doc/LostWords.test.tsx) || grep -a '^(fail)' $P/unit-web.log
e2e() { (cd packages/dispatch && step "web-$1" bun run build:web:test
   step "one-$1" bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=2 --retries=0 --repeat-each=$2 '/lost-words\.e2e\.ts$'; rm -rf $P/one-$1; cp -r e2e/test-results $P/one-$1 2>/dev/null
   step "two-$1" bun run e2e:multiprocess:run --workers=1 --retries=0 --repeat-each=$2 '/lost-words\.multiprocess\.e2e\.ts$'; rm -rf $P/two-$1; cp -r e2e/test-results $P/two-$1 2>/dev/null)
  for r in one two; do grep -aE '✓|✘|passed|^  *[0-9]+ failed|^ *(Error|Expected|Received|Locator):' $P/$r-$1.log | cut -c1-230; find $P/$r-$1 -name error-context.md 2>/dev/null | while read -r c; do echo "-- $c"; grep -aE 'region|were removed|pieces' "$c" | head -8; done; done; }
e2e clean 3
S=packages/proof-editor/src
fault() { git diff --stat | cat; e2e "$1" 1; git checkout -q -- packages; }
sed -i 's/return (client, clock) => !inRanges(named, client, clock);/return (client, clock) => inRanges(named, client, clock);/' $S/lost-words.ts; fault rule-reversed
sed -i 's/lostWords?.rowsRestored(/((_rows: unknown) => {})(/' $S/pending-sync.ts; fault rows-not-read
sed -i 's/isKept: (client, clock) => keepsLetter(artifactId, client, clock)/isKept: (client, clock) => keepsLetter(artifactId, client, clock) \&\& false/' $S/transport.ts; fault letters-not-kept
sed -i 's/setWords(Math.max(1, fitting))/setWords(Math.max(1, fitting + 1))/' packages/dispatch/web/src/features/doc/LostWords.tsx; fault one-word-too-many
(cd packages/proof-editor && step all-editor timeout 1500 bun run test) || { grep -aE '^\(fail\)' $P/all-editor.log | head -30; tail -5 $P/all-editor.log; }
(cd packages/dispatch && step all-web-doc timeout 1500 bun run test:web web/src/features/doc) || { grep -aE '^\(fail\)' $P/all-web-doc.log | head -30; tail -5 $P/all-web-doc.log; }
