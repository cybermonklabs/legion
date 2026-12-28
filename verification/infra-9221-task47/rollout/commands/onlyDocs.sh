#!/usr/bin/env bash
set -o pipefail
git apply "$RT_INPUTS/isolated-docs.patch" && git apply --numstat -z "$RT_INPUTS/isolated-docs.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 612a244813d73d3e4759db8570b4ed9a8282ae65 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
s=0
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/documents e2e/create-document-refusals.e2e.ts -g 'a focus stop|preceding server|project document cursor|open Documents|project Documents mount' || r=$?
echo DOCS_ISOLATED=$r
if test "$r" != 0; then s=1; fi
r=0
bun run test:web web/src/api/project-documents.test.ts web/src/features/project/DocumentList.test.tsx || r=$?
echo DOCS_UNITS=$r
if test "$r" != 0; then s=1; fi
exit $s
