#!/usr/bin/env bash
set -o pipefail
git apply "$RT_INPUTS/review-red.patch" && git apply --numstat -z "$RT_INPUTS/review-red.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 66a7b970b6ffcbc2f229b63840ba134630624fd0 || exit 92
/work/bin/rt-npm-cache bun install --frozen-lockfile || exit 90
cd packages/dispatch || exit 91
r=0
bun run test:web web/src/api/project-documents.test.ts -t 'a cursor refused during rollout|an old list checks its boundary|a missing legacy boundary' || r=$?
echo MIXED_CONTROL=$r
cd "$RT_ROOT" || exit 93
git apply "$RT_INPUTS/review-fix.patch" && git apply --numstat -z "$RT_INPUTS/review-fix.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 8fd812f8fdcae8053df59608ee0ecd8095c72bcb || exit 92
cd packages/dispatch || exit 94
s=0
r=0
bun run test:web web/src/features/project/DocumentList.test.tsx web/src/api/project-documents.test.ts web/src/features/project/IssueBoard.test.tsx web/src/components/RowWindow.test.tsx web/src/components/row-paging.test.ts web/src/features/activity/ActivityTab.test.tsx web/src/features/project/ProjectPage.test.tsx || r=$?
echo UNIT_RESULT=$r
if test "$r" != 0; then s=1; fi
cd "$RT_ROOT" || exit 93
git apply "$RT_INPUTS/style.patch" && git apply --numstat -z "$RT_INPUTS/style.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = 90802f509a308d1476b6044c2fa03b4f89f454e2 || exit 92
cd packages/dispatch || exit 94
r=0
bun run typecheck || r=$?
echo TYPE_RESULT=$r
if test "$r" != 0; then s=1; fi
r=0
bunx biome check e2e/board-pages.e2e.ts e2e/create-document-refusals.e2e.ts web/src/api/project-documents.test.ts web/src/api/project-documents.ts web/src/components/RowWindow.tsx web/src/features/project/DocumentList.test.tsx web/src/features/project/DocumentList.tsx web/src/features/project/IssueBoard.tsx || r=$?
echo STYLE_RESULT=$r
if test "$r" != 0; then s=1; fi
r=0
(bun run build:contracts && DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest || exit 93
bun web/scripts/today-chunks.ts dist && bun web/scripts/bundle-budget.ts dist) || r=$?
echo BUDGET_RESULT=$r
if test "$r" != 0; then s=1; fi
exit $s
