#!/usr/bin/env bash
set -o pipefail
git apply --include='packages/dispatch/e2e/*' "$RT_INPUTS/activity.patch" && git apply --include='packages/dispatch/e2e/*' --numstat -z "$RT_INPUTS/activity.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 24c00c7216c98ddbfcd98ef867c63ec4a26464ba || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run build:contracts && bun run build:web:test || exit 96
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/old e2e/activity.e2e.ts -g 'Activity mounts one window' ; echo ACTIVITY_CONTROL=$?
cd "$RT_ROOT" || exit 98
git apply --exclude='packages/dispatch/e2e/*' "$RT_INPUTS/activity.patch" && git apply --exclude='packages/dispatch/e2e/*' --numstat -z "$RT_INPUTS/activity.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = ef5d5f61ae8e9cd7174464e453210f5c94468d37 || exit 92
cd packages/dispatch || exit 95
bun run build:web:test || exit 97
env DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:?}" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=/work/results/new e2e/activity.e2e.ts
