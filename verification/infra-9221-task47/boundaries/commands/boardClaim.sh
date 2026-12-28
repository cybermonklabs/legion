#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/board-stale.patch" && git apply  --numstat -z "$RT_INPUTS/board-stale.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 07a351a6b1d7e9be118f8548ccb38ea35fac4a73 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/stale e2e/board-pages.e2e.ts -g 'leaving and returning cancels the step' ; echo STALE_CONTROL=$?
cd "$RT_ROOT" || exit 93
git apply  "$RT_INPUTS/board-cancel.patch" && git apply  --numstat -z "$RT_INPUTS/board-cancel.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 800d448551519745a1e4a1649777a7a4105b8654 || exit 92
cd packages/dispatch || exit 94
bun run build:web:test || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/board e2e/board-pages.e2e.ts -g 'Board while page two is loading' || exit 98
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium e2e/refetch-budget.e2e.ts -g "project board's control" || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium e2e/refetch-budget.e2e.ts -g 'project board: 20 title' || exit 98
