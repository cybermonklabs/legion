#!/usr/bin/env bash
set -euo pipefail
    apply_input() {
      git apply "$1"
      git apply --numstat -z "$1" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul
    }
    apply_input "$RT_INPUTS/review-red.patch"
    apply_input "$RT_INPUTS/review-fix.patch"
    tree=$(git write-tree)
    printf "ORIGINAL_TREE=%s\n" "$tree"
    test "$tree" = 8fd812f8fdcae8053df59608ee0ecd8095c72bcb
    apply_input "$RT_INPUTS/focus-diagnostic.patch"
    tree=$(git write-tree)
    printf "DIAGNOSTIC_TREE=%s\n" "$tree"
    test "$tree" = 6c26803bb57525d8518af88beb70caa0a9beb7db
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    cd packages/dispatch
    r=0
    bun run test:web web/src/features/project/IssueBoard.test.tsx -t "a keyboard move the reader stopped, drawn" || r=$?
    printf "FOCUS_UNIT_EXIT=%s\n" "$r"
    bun run build:contracts
    bun run build:web:test
    r=0
    env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/focus e2e/board-pages.e2e.ts -g "each Board column mounts one window" || r=$?
    printf "FOCUS_BROWSER_EXIT=%s\n" "$r"
