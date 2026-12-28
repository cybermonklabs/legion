#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/old-behavior.patch" && git apply  --numstat -z "$RT_INPUTS/old-behavior.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fc9457875a10f05c973c620934dcd6bc5c30fefb || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
bun run test:web web/src/features/project/DocumentList.test.tsx -t 'Load more cancelled with the page count unchanged' ; echo UNIT_CONTROL=$?
cd "$RT_ROOT" || exit 93
git apply  "$RT_INPUTS/corrected.patch" && git apply  --numstat -z "$RT_INPUTS/corrected.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c951ef6016731613c2afd7371061aa51a758a49e || exit 92
cd packages/dispatch || exit 94
s=0
bun run test:web web/src/features/project/DocumentList.test.tsx web/src/api/project-documents.test.ts web/src/features/project/IssueBoard.test.tsx web/src/components/RowWindow.test.tsx web/src/components/row-paging.test.ts web/src/api/query-refresh.test.ts web/src/features/activity/ActivityTab.test.tsx web/src/features/project/ProjectPage.test.tsx web/src/api/board-reads.test.ts web/src/api/board-refresh.test.ts web/src/features/artifacts/ArtifactUpload.test.tsx web/src/components/RowPage.test.tsx || s=$((s|1)); echo "UNIT_STATUS=$s"
bun run test:web web/src/features/issue/IssuePage.test.tsx -t 'Activity|activity' || s=$((s|1)); echo "TAB_STATUS=$s"
bun run typecheck || s=$((s|2)); echo "TYPE_CUMULATIVE=$s"
bunx biome check e2e/activity.e2e.ts e2e/board-drag.ts e2e/board-pages.e2e.ts e2e/board-scale.e2e.ts e2e/create-document-refusals.e2e.ts e2e/refetch-budget.e2e.ts e2e/row-window.ts web/src/api/board-reads.ts web/src/api/event-refresh.ts web/src/api/project-documents.test.ts web/src/api/project-documents.ts web/src/api/query-refresh.ts web/src/components/RowPage.test.tsx web/src/components/RowPage.tsx web/src/components/RowWindow.test.tsx web/src/components/RowWindow.tsx web/src/components/row-paging.test.ts web/src/components/row-paging.ts web/src/features/activity/ActivityTab.test.tsx web/src/features/activity/ActivityTab.tsx web/src/features/activity/SentenceParts.tsx web/src/features/artifacts/ArtifactUpload.tsx web/src/features/artifacts/CreateDocument.tsx web/src/features/doc/ApprovalChip.tsx web/src/features/doc/form-refusals.ts web/src/features/issue/IssuePage.tsx web/src/features/project/DocumentList.test.tsx web/src/features/project/DocumentList.tsx web/src/features/project/IssueBoard.test.tsx web/src/features/project/IssueBoard.tsx web/src/features/project/ProjectPage.test.tsx web/src/features/project/board-cell-read.ts || s=4
echo FINAL_TYPE_STYLE=$s
(bun run build:contracts && DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest || exit 93
bun web/scripts/today-chunks.ts dist && bun web/scripts/bundle-budget.ts dist) || s=5
exit $s
