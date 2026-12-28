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
    test "$tree" = 4f6735ec8f2cc0592731a583c0f7b15db32b1b62
    apply_input "$RT_INPUTS/sideways-focus-control.patch"
    tree=$(git write-tree)
    printf "SIDEWAYS_FOCUS_CONTROL_TREE=%s\n" "$tree"
    test "$tree" = d73297f4388869bfb44e86d377668c040862c312
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    cd packages/dispatch
    bun run build:contracts
    bun run build:web:test
    rc=0
    env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 e2e/board-pages.e2e.ts -g "sideways Board navigation finishes when its source card leaves the window" --output=/work/results/sideways-focus-control || rc=$?
    printf "SIDEWAYS_FOCUS_EXIT=%s\n" "$rc"
    exit "$rc"
