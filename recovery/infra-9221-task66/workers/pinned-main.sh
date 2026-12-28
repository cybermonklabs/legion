set -euo pipefail
out=/work/task66d57-main
mkdir -p "$out"
root=$PWD
status=0
run_check() {
  local name=$1 rc=0
  shift
  "$@" >"$out/$name.log" 2>&1 || rc=$?
  printf 'RESULT %s exit=%d\n' "$name" "$rc" | tee -a "$out/status.txt"
  return "$rc"
}
browse() {
  local name=$1
  shift
  run_check "$name" env DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output "$out/$name" --trace=on "$@" || status=1
  jq -e '(.errors | length) == 0 and (.stats | .expected > 0 and .unexpected == 0 and .skipped == 0 and .flaky == 0)' "$out/$name.json" || status=1
}
[[ $(git rev-parse HEAD) == 9cfd531a9788ef5fe31202c9890291a51169d6d4 ]]
base_tree=$(git write-tree)
[[ "$base_tree" == fcf71f64c9d1dc07695d0a750bfbcf015be05f46 ]]
printf '%s\n' "$base_tree" | tee "$out/trees.txt"
snapshot=$out/design-base
mkdir -p "$snapshot/files"
printf '%s\n' base > "$snapshot/state"
printf '%s\n' packages/dispatch/web/src/ packages/proof-editor/src/ > "$snapshot/paths"
git ls-files -z -- packages/dispatch/web/src packages/proof-editor/src | git checkout-index --prefix="$snapshot/files/" --stdin -z
printf '%s  %s\n' 8726deb7d46e3ae62a360a14d4e6b979faa6dc7ed2adf81c7ea482950af075e9 "$RT_INPUTS/source.patch" | sha256sum -c -
git apply --cached "$RT_INPUTS/source.patch"
[[ $(git write-tree) == 99a2dd40633e1fe8c157d844809b0f545901ced1 ]]
printf '%s\n' 99a2dd40633e1fe8c157d844809b0f545901ced1 | tee -a "$out/trees.txt"
git diff --cached --no-renames --name-only --diff-filter=AM -z "$base_tree" | git checkout-index -f -z --stdin
git diff --cached --no-renames --name-only --diff-filter=D -z "$base_tree" | xargs -0r rm --
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd "$root/packages/dispatch"
run_check contracts bun run build:contracts
run_check design env TEST_SRCDIR="$out" DESIGN_LINT_BASE_STATE=design-base/state bash "$root/scripts/check-biome-design.sh" || status=1
grep '^check-biome-design:' "$out/design.log" || status=1
run_check types env NODE_OPTIONS=--max-old-space-size=6144 bun x --no-install tsc -b web/tsconfig.app.json e2e/tsconfig.json --pretty false || status=1
run_check selection env DATABASE_URL="$LEGION_TEST_PG_DSN" bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --project=iphone --list e2e/header-ask-card.e2e.ts e2e/inbox-layout-widths.e2e.ts e2e/inbox-filter-view.e2e.ts e2e/control-floor.e2e.ts || status=1
run_check production-build bun run build:web || status=1
run_check test-build bun run build:web:test
browse plan-overlap --project=chromium e2e/issue-header-plan-overlap.e2e.ts
browse header --project=chromium --project=webkit --project=iphone e2e/issue-header-sidebar.e2e.ts
browse contents --project=chromium --project=webkit --project=iphone e2e/issue-contents-width.e2e.ts
browse navigation --project=chromium --project=webkit e2e/issue-page-d.e2e.ts -g 'after changing readers|another tab.s issue.page choice keeps (a nested scrolled thread|the phone sidebar)|switching readers leaves an offscreen linked card'
run_check units bun run test:web web/src/features/margin/MarginSheet.test.tsx web/src/features/issue/IssueHeader.test.tsx web/src/features/issue-page/IssueHeader.test.tsx web/src/features/issue-page/foot-inset.test.tsx || status=1
[[ $(git write-tree) == 99a2dd40633e1fe8c157d844809b0f545901ced1 ]]
cat "$out/status.txt"
exit "$status"
