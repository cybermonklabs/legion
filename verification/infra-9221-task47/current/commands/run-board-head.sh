#!/usr/bin/env bash
set -euo pipefail
    expected=$1
    git apply "$RT_INPUTS/board.patch"
    git apply --numstat -z "$RT_INPUTS/board.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul
    tree=$(git write-tree)
    printf "BOARD_DELIVERY_TREE=%s\n" "$tree"
    test "$tree" = "$expected"
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    cd packages/dispatch
    bun run test:web web/src/features/project/IssueBoard.test.tsx web/src/components/RowWindow.test.tsx
    bun run build:contracts
    bun run build:web:test
    env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=1 --retries=0 e2e/board-pages.e2e.ts --output=/work/results/board-head
