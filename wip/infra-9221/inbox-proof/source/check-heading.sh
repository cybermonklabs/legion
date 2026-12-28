#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} && -z ${DISPATCH_E2E_WEB_DIST:-} ]]
root=$PWD
out=/work/heading-results
stage=$(mktemp -d "${TMPDIR:?}/w19-heading.XXXXXXXX")
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
cp "$stage/identity" "$out/identity"
cat "$out/identity"
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
tree=683deaebff27dc0244eb37371e5d1aa9eadc03b6
test "$(git rev-parse HEAD)" = "$base"
git diff --exit-code HEAD --

/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts && bun run build:web:test)

browser() (
  local name=$1 code=0
  shift
  cd "$root/packages/dispatch"
  env DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output="$out/$name-results" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf 'W19_HEADING %s %s\n' "$name" "$code" | tee -a "$out/verdict"
  jq -ce '.stats' "$out/$name.json" | tee -a "$out/verdict"
  return "$code"
)

spec=packages/dispatch/e2e/inbox-threads.e2e.ts
control_title='an issue thread.s expanded Inbox header can change its issue priority'
git apply --include="$spec" "$stage/heading-current.patch"
control=0
browser control --project=chromium e2e/inbox-threads.e2e.ts -g "$control_title" || control=$?
git restore --source="$base" -- "$spec"
phase=0
if [[ $control != 1 ]] ||
  ! jq -e '.stats | .unexpected == 1 and .expected == 0 and .skipped == 0 and .flaky == 0' "$out/control.json" ||
  ! jq -e '[..|objects|select(.status? == "failed" and (.error.message? | type=="string"))|.error.message] | length==1 and all(contains("priority") or contains("Priority"))' "$out/control.json"; then
  printf 'W19_HEADING_BASELINE UNKNOWN: did not isolate the missing priority control\n' | tee -a "$out/verdict"
  phase=1
fi

git apply --index "$stage/heading-current.patch"
[[ $(git write-tree) == "$tree" ]]
printf 'W19_HEADING_TREE %s\n' "$tree" | tee -a "$out/verdict"
mapfile -t lint_paths < <(git diff --cached --name-only -- '*.ts' '*.tsx')
(( ${#lint_paths[@]} > 0 ))
bun x --no-install biome check "${lint_paths[@]}" 2>&1 | tee "$out/style.log" || phase=1
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts && bun run build:web:test)
browser chromium --project=chromium e2e/inbox-threads.e2e.ts --trace on || phase=1
browser iphone --project=iphone e2e/inbox-threads.e2e.ts --trace on || phase=1
for arm in chromium iphone; do
  jq -e '.stats | .expected > 0 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/$arm.json" || phase=1
done
(cd packages/dispatch && bun x --no-install tsc -b web/tsconfig.test.json --noCheck && bun x --no-install tsc -p e2e/tsconfig.json --noEmit) 2>&1 | tee "$out/types.log" || phase=1
(cd packages/dispatch && bun run test:web web/src/features/inbox && bun run build:web -- --manifest && bun run check:bundle-budget) 2>&1 | tee "$out/units-budget.log" || phase=1
(cd packages/envoy && go test ./internal/dispatch/api -run '^(TestInboxCarriesDocumentForDocumentAsks|TestInboxHydratesTheSameThreadsAsAskReads|TestMyRepliesListsACommentThreadASessionRepliedIn|TestMyRepliesListsDocumentAndMessageThreads)$' -count=1 -v) 2>&1 | tee "$out/api.log" || phase=1
if [[ $(grep -cE '^--- PASS: Test(InboxCarriesDocumentForDocumentAsks|InboxHydratesTheSameThreadsAsAskReads|MyRepliesListsACommentThreadASessionRepliedIn|MyRepliesListsDocumentAndMessageThreads)\b' "$out/api.log") != 4 ]]; then
  printf 'W19_HEADING_API UNKNOWN: expected all four existing producer compatibility cases\n' | tee -a "$out/verdict"
  phase=1
fi
bazel run //:gazelle 2>&1 | tee "$out/gazelle.log" || phase=1
if ! git diff --exit-code --stat; then phase=1; fi
[[ $(git write-tree) == "$tree" ]]
cat "$out/verdict"
exit "$phase"
