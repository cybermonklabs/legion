#!/usr/bin/env bash
set -euo pipefail
    apply_input() {
      git apply "$1"
      git apply --numstat -z "$1" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul
    }
    apply_input "$RT_INPUTS/review-red.patch"
    apply_input "$RT_INPUTS/review-fix.patch"
    apply_input "$RT_INPUTS/style.patch"
    apply_input "$RT_INPUTS/candidate.patch"
    tree=$(git write-tree)
    printf "CANDIDATE_TREE=%s\n" "$tree"
    test "$tree" = 0f5180d6dc614794eb74b417cc4eb97bfda5f715
    apply_input "$RT_INPUTS/held-focus-control.patch"
    tree=$(git write-tree)
    printf "HELD_FOCUS_CONTROL_TREE=%s\n" "$tree"
    test "$tree" = ba9728305b7e57dad1825e786fe9839e687e2f0b
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    cd packages/dispatch
    bun run build:contracts
    bun run build:web:test
    rc=0
    env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 e2e/board-pages.e2e.ts -g "a Board card takes focus back after scrolling away while its move is pending" --output=/work/results/held-focus-control || rc=$?
    printf "HELD_FOCUS_EXIT=%s\n" "$rc"
    exit "$rc"
