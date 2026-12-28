#!/usr/bin/env bash
set -euo pipefail
    expected=$1
    apply_input() {
      git apply "$1"
      git apply --numstat -z "$1" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul
    }
    apply_input "$RT_INPUTS/review-red.patch"
    apply_input "$RT_INPUTS/review-fix.patch"
    apply_input "$RT_INPUTS/style.patch"
    tree=$(git write-tree)
    printf "ORIGINAL_PRIVATE_TREE=%s\n" "$tree"
    test "$tree" = 90802f509a308d1476b6044c2fa03b4f89f454e2
    apply_input "$RT_INPUTS/candidate.patch"
    tree=$(git write-tree)
    printf "CANDIDATE_TREE=%s\n" "$tree"
    test "$tree" = "$expected"
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    cd packages/dispatch
    status=0
    check() {
      local verdict=$1 rc=0
      shift
      "$@" || rc=$?
      printf "%s=%s\n" "$verdict" "$rc"
      if (( rc != 0 )); then status=1; fi
    }
    check UNIT_RESULT bun run test:web web/src/features/project/DocumentList.test.tsx web/src/api/project-documents.test.ts web/src/features/project/IssueBoard.test.tsx web/src/components/RowWindow.test.tsx web/src/components/row-paging.test.ts web/src/features/activity/ActivityTab.test.tsx web/src/features/project/ProjectPage.test.tsx
    check TYPE_RESULT bun run typecheck
    check STYLE_RESULT bunx biome check e2e/board-pages.e2e.ts e2e/create-document-refusals.e2e.ts web/src/api/project-documents.test.ts web/src/api/project-documents.ts web/src/components/RowWindow.tsx web/src/features/project/DocumentList.test.tsx web/src/features/project/DocumentList.tsx web/src/features/project/IssueBoard.test.tsx web/src/features/project/IssueBoard.tsx
    bun run build:contracts
    bun run build:web:test
    browser() {
      env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 "$@"
    }
    check BOARD browser --project=chromium --project=webkit --project=iphone e2e/board-pages.e2e.ts --output=/work/results/board
    check DOCS_MOVES browser --project=chromium e2e/create-document-refusals.e2e.ts e2e/board.e2e.ts --output=/work/results/docs
    check REJECT_ZERO browser --project=chromium e2e/refetch-budget.e2e.ts -g "project board.s control" --output=/work/results/zero-control
    check NONZERO browser --project=chromium e2e/refetch-budget.e2e.ts -g "project board: 20 title" --output=/work/results/nonzero
    budget() {
      DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest &&
        bun web/scripts/today-chunks.ts dist && bun web/scripts/bundle-budget.ts dist
    }
    check BUDGET_RESULT budget
    exit "$status"
