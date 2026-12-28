#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/old-behavior.patch" && git apply  --numstat -z "$RT_INPUTS/old-behavior.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fc9457875a10f05c973c620934dcd6bc5c30fefb || exit 92
git apply  "$RT_INPUTS/corrected.patch" && git apply  --numstat -z "$RT_INPUTS/corrected.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c951ef6016731613c2afd7371061aa51a758a49e || exit 92
git apply  "$RT_INPUTS/boundary-control.patch" && git apply  --numstat -z "$RT_INPUTS/boundary-control.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c84259825dd121f23b254b478d7e8bf501333218 || exit 92
git apply  "$RT_INPUTS/boundary-fix.patch" && git apply  --numstat -z "$RT_INPUTS/boundary-fix.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = b96d8e4e09b9649087d77a7daab4e95a8b1b6cf8 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
s=0
bun run test:web web/src/features/project/DocumentList.test.tsx web/src/api/project-documents.test.ts web/src/features/project/IssueBoard.test.tsx web/src/components/RowWindow.test.tsx web/src/components/row-paging.test.ts web/src/features/activity/ActivityTab.test.tsx web/src/features/project/ProjectPage.test.tsx || s=1
echo UNIT_RESULT=$s
bun run typecheck || s=2
echo TYPE_RESULT=$s
bunx biome check e2e/board-pages.e2e.ts e2e/create-document-refusals.e2e.ts web/src/api/project-documents.test.ts web/src/api/project-documents.ts web/src/components/RowWindow.tsx web/src/features/project/DocumentList.test.tsx web/src/features/project/DocumentList.tsx web/src/features/project/IssueBoard.tsx || s=4
echo STYLE_RESULT=$s
(bun run build:contracts && DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest || exit 93
bun web/scripts/today-chunks.ts dist && bun web/scripts/bundle-budget.ts dist) || s=5
exit $s
