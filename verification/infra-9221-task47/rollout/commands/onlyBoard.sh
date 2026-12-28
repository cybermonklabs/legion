#!/usr/bin/env bash
set -o pipefail
git apply "$RT_INPUTS/isolated-board.patch" && git apply --numstat -z "$RT_INPUTS/isolated-board.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 7d373b2a409d09ac86ef5c06222b026bb0c4e0fe || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
s=0
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/board e2e/board-pages.e2e.ts -g 'Board while page two is loading|each Board column mounts|a choice made while a refused Board move|a reader.s own choice' || r=$?
echo BOARD_ISOLATED=$r
if test "$r" != 0; then s=1; fi
r=0
bun run test:web web/src/features/project/IssueBoard.test.tsx -t 'Shift\+L|keyboard move|focus follows|refused drag|card moves' || r=$?
echo MOVE_UNITS=$r
if test "$r" != 0; then s=1; fi
exit $s
