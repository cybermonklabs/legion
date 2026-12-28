#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} && -z ${DISPATCH_E2E_WEB_DIST:-} ]]
root=$PWD
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-toolbar-browser.XXXXXXXX")
out=/work/heading-toolbar-browser-results
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD --
env GIT_INDEX_FILE="$stage/index" git read-tree "$base"
env GIT_INDEX_FILE="$stage/index" git apply --cached "$stage/heading-toolbar.patch"
tree=$(env GIT_INDEX_FILE="$stage/index" git write-tree)
[[ $tree == "$(<"$stage/heading-toolbar.tree")" ]]
git read-tree -m -u "$base" "$tree"
[[ $(git write-tree) == "$tree" ]]
printf 'W19_TOOLBAR_BROWSER_TREE %s\n' "$tree" | tee "$out/verdict"
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts && bun run build:web:test)

browser() (
  local arm=$1 profile=$2 status=0
  shift 2
  cd "$root/packages/dispatch"
  env DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$arm.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 --trace on \
    --reporter=line,json --output="$out/$arm-results" --project="$profile" "$@" 2>&1 | tee "$out/$arm.log" || status=$?
  printf 'W19_TOOLBAR_BROWSER %s %s\n' "$arm" "$status" | tee -a "$out/verdict"
  jq -ce '.stats' "$out/$arm.json" | tee -a "$out/verdict"
  exit "$status"
)
phase=0
browser chromium chromium e2e/inbox-threads.e2e.ts || phase=1
browser iphone iphone e2e/inbox-threads.e2e.ts || phase=1
jq -e '.stats | .expected == 11 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/chromium.json" || phase=1
jq -e '.stats | .expected == 3 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/iphone.json" || phase=1
(cd packages/dispatch && bun x --no-install tsc -b web/tsconfig.test.json --noCheck && bun x --no-install tsc -p e2e/tsconfig.json --noEmit) 2>&1 | tee "$out/types.log" || phase=1
printf 'W19_TOOLBAR_OWNED_BROWSER_PHASE %s\n' "$phase" | tee -a "$out/verdict"

shared=0
browser shared-copy chromium e2e/inbox.e2e.ts -g 'ask cards show urgency accents and copy their session ID, title, and tmux target' || shared=1
browser shared-focus chromium e2e/focus-after-landing.e2e.ts -g 'Un-snooze hands the focus on once its write lands' || shared=1
browser shared-tag chromium e2e/list-parts.e2e.ts -g 'Inbox drawer thread cards draw the priority tag and the relative ages @phone' || shared=1
for arm in shared-copy shared-focus shared-tag; do
  if ! jq -e '.stats | .expected + .unexpected == 1 and .skipped == 0 and .flaky == 0' "$out/$arm.json"; then
    printf 'W19_TOOLBAR_SHARED_BROWSER %s UNKNOWN\n' "$arm" | tee -a "$out/verdict"
    shared=1
  fi
done
printf 'W19_TOOLBAR_SHARED_BROWSER_PHASE %s\n' "$shared" | tee -a "$out/verdict"
if ! git diff --exit-code --stat; then phase=1; fi
[[ $(git write-tree) == "$tree" ]]
cat "$out/verdict"
exit "$(( phase || shared ))"
