#!/usr/bin/env bash
set -euo pipefail

pinned=$1
expected_tree=$2
markdown_driver=$3
table_driver=$4
bundle=$RT_INPUTS/viewer.bundle
git bundle verify "$bundle"
git fetch --no-tags "$bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$pinned"
git switch --detach "$pinned"
test "$(git rev-parse HEAD^{tree})" = "$expected_tree"
printf 'VIEWER_COMPOSITION=%s TREE=%s\n' "$pinned" "$expected_tree"
root=$(pwd)
printf '%s' "$markdown_driver" | base64 -d > packages/dispatch/e2e/measure-verified-markdown.e2e.ts
printf '%s' "$table_driver" | base64 -d > packages/dispatch/e2e/measure-verified-table.e2e.ts
mkdir -p /work/out
/work/bin/rt-npm-cache bun install --frozen-lockfile

status=0
run() {
  local name=$1 result=0
  shift
  "$@" || result=$?
  printf 'VIEWER_CHECK %s exit=%d\n' "$name" "$result"
  if ((result != 0)); then status=1; fi
}

cd "$root/packages/dispatch"
run table-unit bun run test:web web/src/features/artifacts/delimited.test.ts web/src/features/artifacts/logged-table.test.ts
run view-typecheck env NODE_OPTIONS=--max-old-space-size=8192 bun run typecheck
bun run build:contracts
run parser-unit bun --cwd "$root/packages/proof-editor" test --timeout 47000 \
  --preload @legion/test-fixtures/row-deadline tests/parser-patches-cost.test.ts
bun run build:web:test
run web-chromium env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/chromium.json \
  bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json --output=/work/out/chromium \
  e2e/file-views-base.e2e.ts e2e/file-views-html.e2e.ts e2e/file-views-markdown.e2e.ts \
  e2e/file-views-media.e2e.ts e2e/file-views-pdf.e2e.ts e2e/file-views-table.e2e.ts e2e/pictures.e2e.ts
run web-cross-engine env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/cross-engine.json \
  bunx --no-install playwright test --config e2e/playwright.config.ts --project=firefox --project=webkit --workers=1 --retries=0 --reporter=list,json --output=/work/out/cross-engine \
  e2e/file-views-base.e2e.ts e2e/file-views-html.e2e.ts e2e/file-views-media.e2e.ts e2e/file-views-pdf.e2e.ts
run file-page-policy env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/file-page-policy.json \
  bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json --output=/work/out/file-page-policy \
  e2e/csp.e2e.ts --grep 'issue-file-(html|csv|pdf|video)|own policy|video view holds|is reported and counted'
run artifact-upload env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/artifact-upload.json \
  bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json --output=/work/out/artifact-upload \
  e2e/artifacts.e2e.ts --grep 'artifacts upload, version, references, and phone layout'
run file-limit-timing env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/file-limit-timing.json \
  bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json --output=/work/out/file-limit-timing \
  e2e/measure-verified-markdown.e2e.ts e2e/measure-verified-table.e2e.ts

cd "$root/packages/envoy"
run file-page-api env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -v -count=1 -run '^(TestAFramedPageVersionAnswersASandboxedPage|TestAPageVersionOutsideAFrameIsADownload|TestAPageVersionAnswers304ToItsOwnTag|TestADocumentVersionIsNotAPage|TestAFilePageRejectsAnUnknownVersion|TestADocumentSocketRefusesANullOrigin|TestALiveSocketRefusesANullOriginWithCookie|TestAForeignOriginIsRefused)$' ./internal/dispatch/api
run file-page-routes env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -v -count=1 -run '^(TestCookieAuthenticatedUnsafeRequestsRequireSameOrigin|TestThePagePolicyLetsMediaPlayFromBlob)$' ./internal/dispatch/routes
exit "$status"
