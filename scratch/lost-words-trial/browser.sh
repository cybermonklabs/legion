set -uo pipefail
mkdir -p /work/proof /work/tmp; export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin; P=/work/proof
step() { n=$1; shift; "$@" > $P/$n.log 2>&1; rc=$?; echo "== $n rc=$rc"; [ $rc = 0 ] || tail -n "${LINES_ON_FAILURE:-40}" $P/$n.log; }
step install /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
step gen-api bun packages/contracts/scripts/gen-api.ts
F=$(git diff --name-only 7afa4bbe1002 HEAD | grep -E '\.(ts|tsx)$' | grep -v '^scratch/')
step biome bunx biome check $F
(cd packages/dispatch && step contracts bun run build:contracts)
(cd packages/proof-editor && step types-editor bun run typecheck)
(cd packages/dispatch && step types-web bun run typecheck)
(cd packages/proof-editor && step unit-editor bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/lost-words.test.ts tests/put-back.test.ts tests/pending-sync.test.ts tests/connection-reports.test.ts tests/unload-fallback.test.ts)
(cd packages/dispatch && step unit-web bun run test:web web/src/features/doc/LostWords.test.tsx web/src/features/doc/UnsavedInput.test.tsx web/src/features/doc/pending-sync.test.ts)
e2e() { export LINES_ON_FAILURE=160
  (cd packages/dispatch && step "web-$1" bun run build:web:test
   step "one-$1" bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=2 --retries=0 '/lost-words\.e2e\.ts$'
   step "two-$1" bun run e2e:multiprocess:run --workers=2 --retries=0 '/lost-words\.multiprocess\.e2e\.ts$')
  grep -aE '✓|✘|passed|failed|^  *[0-9]+\) ' $P/one-$1.log $P/two-$1.log | sed 's#/work/proof/##' | cut -c1-240 | sort -u; }
e2e clean
S=packages/proof-editor/src
sed -i 's/return (client, clock) => !inRanges(named, client, clock);/return (client, clock) => inRanges(named, client, clock);/' $S/lost-words.ts; git diff --stat; LINES=1 e2e rule-reversed | grep -vE '^ {4}' | cut -c1-240; git checkout -q -- $S
sed -i 's/lostWords?.rowsRestored(/((_rows: unknown) => {})(/' $S/pending-sync.ts; git diff --stat; e2e rows-not-read | grep -vE '^ {4}' | cut -c1-240; git checkout -q -- $S
