set -uo pipefail
mkdir -p /work/proof /work/tmp; export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin; P=/work/proof
step() { n=$1; shift; "$@" > $P/$n.log 2>&1; rc=$?; echo "== $n rc=$rc"; return $rc; }
step install /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
step gen-api bun packages/contracts/scripts/gen-api.ts
F=$(git diff --name-only 7afa4bbe1002 HEAD | grep -E '\.(ts|tsx)$' | grep -v '^scratch/')
step biome bunx biome check $F || tail -60 $P/biome.log
(cd packages/dispatch && step contracts bun run build:contracts)
(cd packages/dispatch && step types-web bun run typecheck) || tail -20 $P/types-web.log
(cd packages/dispatch && step all-web timeout 1800 bun run test:web web/src) || grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' $P/all-web.log | sort -u | head -40
L=scratch/lost-words-trial/faults2.py; cp $L /work/tmp/faults2.py
for f in said-each-time region-comes-late; do python3 -I /work/tmp/faults2.py $f
  (cd packages/dispatch && step "$f" bun run test:web web/src/features/doc/LostWords.test.tsx); grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' $P/$f.log | sort -u; git checkout -q -- packages; done
(cd packages/dispatch && step web-build bun run build:web:test
 step one bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=3 --retries=0 '/(lost-words|held-keys.*|unsaved.*|unsent.*)\.e2e\.ts$'
 step two bun run e2e:multiprocess:run --workers=1 --retries=0 '/lost-words\.multiprocess\.e2e\.ts$')
for r in one two; do grep -aE '✓|✘|passed|^  *[0-9]+ (failed|skipped)|^ *(Error|Expected|Received|Locator):' $P/$r.log | cut -c1-210; done
