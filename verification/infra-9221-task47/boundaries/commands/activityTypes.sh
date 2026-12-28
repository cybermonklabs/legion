#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/activity.patch" && git apply  --numstat -z "$RT_INPUTS/activity.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = ef5d5f61ae8e9cd7174464e453210f5c94468d37 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
s=0
bun run test:web web/src/components/{RowPage.test.tsx,RowWindow.test.tsx,row-paging.test.ts} web/src/features/activity/ActivityTab.test.tsx || s=1
bun run test:web web/src/features/issue/IssuePage.test.tsx -t 'Activity|activity' || s=2
bun run typecheck || s=3
bunx biome check e2e/activity.e2e.ts e2e/row-window.ts web/src/components/RowPage.test.tsx web/src/components/RowPage.tsx web/src/components/RowWindow.test.tsx web/src/components/RowWindow.tsx web/src/components/row-paging.test.ts web/src/components/row-paging.ts web/src/features/activity/ActivityTab.test.tsx web/src/features/activity/ActivityTab.tsx web/src/features/activity/SentenceParts.tsx web/src/features/issue/IssuePage.tsx || s=4
echo UNIT_TYPE_STYLE=$s
(bun run build:contracts && DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest || exit 93
bun web/scripts/today-chunks.ts dist && bun web/scripts/bundle-budget.ts dist) || s=5
exit $s
