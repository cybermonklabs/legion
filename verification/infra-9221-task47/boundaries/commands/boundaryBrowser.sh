#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/old-behavior.patch" && git apply  --numstat -z "$RT_INPUTS/old-behavior.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fc9457875a10f05c973c620934dcd6bc5c30fefb || exit 92
git apply  "$RT_INPUTS/corrected.patch" && git apply  --numstat -z "$RT_INPUTS/corrected.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c951ef6016731613c2afd7371061aa51a758a49e || exit 92
git apply  "$RT_INPUTS/boundary-control.patch" && git apply  --numstat -z "$RT_INPUTS/boundary-control.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c84259825dd121f23b254b478d7e8bf501333218 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/before e2e/board-pages.e2e.ts e2e/create-document-refusals.e2e.ts -g 'one key crosses the page|focus stop when a write' ; echo BOUNDARY_CONTROL=$?
cd "$RT_ROOT" || exit 93
git apply  "$RT_INPUTS/boundary-fix.patch" && git apply  --numstat -z "$RT_INPUTS/boundary-fix.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = b96d8e4e09b9649087d77a7daab4e95a8b1b6cf8 || exit 92
cd packages/dispatch || exit 94
bun run build:web:test || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium --project=webkit --project=iphone e2e/board-pages.e2e.ts --output=/work/results/board || exit 98
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/docs e2e/create-document-refusals.e2e.ts e2e/board.e2e.ts
