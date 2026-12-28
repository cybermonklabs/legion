#!/usr/bin/env bash
set -o pipefail
git apply "$RT_INPUTS/review-red.patch" && git apply --numstat -z "$RT_INPUTS/review-red.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 66a7b970b6ffcbc2f229b63840ba134630624fd0 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/aria-before e2e/board-pages.e2e.ts -g 'one key crosses the page' || r=$?
echo ARIA_CONTROL=$r
cd "$RT_ROOT" || exit 93
git apply "$RT_INPUTS/review-fix.patch" && git apply --numstat -z "$RT_INPUTS/review-fix.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 8fd812f8fdcae8053df59608ee0ecd8095c72bcb || exit 92
cd packages/dispatch || exit 94
bun run build:web:test || exit 97
s=0
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium --project=webkit --project=iphone e2e/board-pages.e2e.ts --output=/work/results/board || r=$?
echo BOARD=$r
if test "$r" != 0; then s=1; fi
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/docs e2e/create-document-refusals.e2e.ts e2e/board.e2e.ts || r=$?
echo DOCS_MOVES=$r
if test "$r" != 0; then s=1; fi
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium e2e/refetch-budget.e2e.ts -g "project board's control" || r=$?
echo REJECT_ZERO=$r
if test "$r" != 0; then s=1; fi
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --project=chromium e2e/refetch-budget.e2e.ts -g 'project board: 20 title' || r=$?
echo NONZERO=$r
if test "$r" != 0; then s=1; fi
exit $s
