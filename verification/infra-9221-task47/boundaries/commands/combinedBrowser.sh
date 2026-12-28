#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/old-behavior.patch" && git apply  --numstat -z "$RT_INPUTS/old-behavior.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fc9457875a10f05c973c620934dcd6bc5c30fefb || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/old e2e/board-pages.e2e.ts -g 'one sideways key' ; echo FOCUS_CONTROL=$?
cd "$RT_ROOT" || exit 93
git apply  "$RT_INPUTS/corrected.patch" && git apply  --numstat -z "$RT_INPUTS/corrected.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c951ef6016731613c2afd7371061aa51a758a49e || exit 92
cd packages/dispatch || exit 94
bun run build:web:test || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium e2e/refetch-budget.e2e.ts -g "project board's control" || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium e2e/refetch-budget.e2e.ts -g 'project board: 20 title' || exit 98
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium --project=webkit --project=iphone --output=/work/results/board e2e/board-pages.e2e.ts e2e/header-only-table.e2e.ts e2e/inbox-reply-focus.e2e.ts e2e/insert-menu-items.e2e.ts e2e/paste-recovery.e2e.ts e2e/served-addresses.e2e.ts || exit 99
env DISPATCH_BOARD_SCALE=after DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/rest e2e/board.e2e.ts e2e/board-scale.e2e.ts e2e/board-claims.e2e.ts e2e/board-roots.e2e.ts e2e/create-document-refusals.e2e.ts e2e/activity.e2e.ts
