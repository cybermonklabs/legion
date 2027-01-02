set -uo pipefail
mkdir -p /work/proof /work/tmp; export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin; P=/work/proof
step() { n=$1; shift; "$@" > $P/$n.log 2>&1; rc=$?; echo "== $n rc=$rc"; return $rc; }
step install /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
step gen-api bun packages/contracts/scripts/gen-api.ts
F=$(git diff --name-only 7afa4bbe1002 HEAD | grep -E '\.(ts|tsx)$' | grep -v '^scratch/')
step biome bunx biome check --error-on-warnings $F || tail -40 $P/biome.log
(cd packages/dispatch && step contracts bun run build:contracts)
(cd packages/proof-editor && step types-editor bun run typecheck) || tail -20 $P/types-editor.log
(cd packages/dispatch && step types-web bun run typecheck) || tail -20 $P/types-web.log
editor() { (cd packages/proof-editor && step "$1" bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/put-back.test.ts); grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' $P/$1.log; }
web() { (cd packages/dispatch && step "$1" bun run test:web web/src/features/doc/LostWords.test.tsx); grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)' $P/$1.log; }
phone() { (cd packages/dispatch && step "web-$1" bun run build:web:test
  step "phone-$1" bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=2 --retries=0 '/lost-words\.e2e\.ts$'); grep -aE '✓|✘|passed|failed$|Error: ' $P/phone-$1.log | cut -c1-200; }
editor editor-clean; web web-clean; phone clean
L=scratch/lost-words-trial/faults2.py; cp $L /work/tmp/faults2.py
for f in $(python3 -I $L); do python3 -I /work/tmp/faults2.py $f
  if git diff --name-only | grep -q put-back.ts; then editor "$f"; else web "$f"; fi; git checkout -q -- packages; done
sed -i 's/setWords(Math.max(1, fitting))/setWords(Math.max(1, fitting + 1))/' packages/dispatch/web/src/features/doc/LostWords.tsx; git diff --stat; phone one-word-too-many; git checkout -q -- packages
