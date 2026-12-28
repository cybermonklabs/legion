#!/usr/bin/env bash
set -euo pipefail

printf '%s' "$1" | base64 -d | git apply
# The browser image is selected by the runner, not part of the candidate's tree.
git add packages/dispatch/e2e/file-views-markdown.e2e.ts packages/dispatch/web/src/features/artifacts/FileMarkdown.tsx packages/dispatch/web/src/features/artifacts/markdown-chunks.ts packages/dispatch/web/src/features/artifacts/markdown-chunks.test.ts packages/proof-editor/tests/parser-patches-cost.test.ts patches/micromark@4.0.2.patch
git rm --cached .github/ci-images.yaml
test "$(git write-tree)" = d0658d013a6e5ee0f363cb0677a5cfcb20749bc6
printf 'MARKDOWN_CANDIDATE=033eb208bdb8a60fa4766d6f1c9ccaf535b43df9 TREE=d0658d013a6e5ee0f363cb0677a5cfcb20749bc6\n'
printf '%s' "$2" | base64 -d > packages/dispatch/e2e/measure-verified-markdown.e2e.ts

root=$(pwd)
/work/bin/rt-npm-cache bun install --frozen-lockfile
status=0
run() {
  local name=$1 result=0
  shift
  "$@" || result=$?
  printf 'MARKDOWN_CHECK %s exit=%d\n' "$name" "$result"
  if ((result != 0)); then status=1; fi
}
bun run --cwd "$root/packages/dispatch" build:contracts
cd "$root/packages/proof-editor"
run parser-cost-and-fidelity bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/parser-patches-cost.test.ts tests/parse-order.test.ts src/tests/raw-html-import.test.ts
cd "$root/packages/dispatch"
run reading-surface bun run test:web web/src/features/refs/markdown-surfaces.test.tsx
bun run build:web:test
run exact-browser-proof env DATABASE_URL="$LEGION_TEST_PG_DSN" bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list e2e/file-views-markdown.e2e.ts e2e/measure-verified-markdown.e2e.ts
run reading-page env DATABASE_URL="$LEGION_TEST_PG_DSN" bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list e2e/reading-pages.e2e.ts --grep artifact-file-markdown
exit "$status"
