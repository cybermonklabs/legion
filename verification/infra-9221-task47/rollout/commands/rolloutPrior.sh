#!/usr/bin/env bash
set -o pipefail
git apply "$RT_INPUTS/review-red.patch" && git apply --numstat -z "$RT_INPUTS/review-red.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 66a7b970b6ffcbc2f229b63840ba134630624fd0 || exit 92
git apply "$RT_INPUTS/old-server.patch" && git apply --numstat -z "$RT_INPUTS/old-server.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fb367747a6a2e5d9ab6ccca51c117695ccb45d38 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
r=0
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/before e2e/create-document-refusals.e2e.ts -g 'with the preceding server' || r=$?
echo DELETION_CONTROL=$r
cd "$RT_ROOT" || exit 93
git apply "$RT_INPUTS/review-fix.patch" && git apply --numstat -z "$RT_INPUTS/review-fix.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 826658cbfe9de97fc6b695cc9a9af2ddae0f09c6 || exit 92
cd packages/dispatch || exit 94
bun run build:web:test || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/after e2e/create-document-refusals.e2e.ts -g 'with the preceding server'
