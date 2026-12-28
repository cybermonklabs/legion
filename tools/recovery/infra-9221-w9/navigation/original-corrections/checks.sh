#!/usr/bin/env bash
set -euo pipefail
stage=$1
out=/work/w9-fixture
mkdir -p "$out"
substrate=4c2813e03b932b852fa8c0be23c2fde8da45b747
main=f528cc30b7c0022e80515b6bab5451790f3188d2
main_tree=8edfa3961714a32df18336e25ca66906edcdee9f
source_head=26990c32f07710167241b116133c78ea458cf47c
parent=8d2b0f0a48998e920ab05b8324b577980c0d7931
source_tree=26d26231e18544aed8ac67c6833e91aa68643080
test "$(git rev-parse HEAD)" = "$substrate"
test "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD 'HEAD^{tree}')" = "$(printf '%s\n' "$main" "$main_tree")"
withmain() { env GIT_ALTERNATE_OBJECT_DIRECTORIES="$RT_SECOND_ROOT/.git/objects" "$@"; }
test "$(git hash-object -w -t commit "$stage/proof.commit")" = "$source_head"
test "$(git hash-object -w -t commit "$stage/parent.commit")" = "$parent"
test "$(git cat-file -p "$source_head" | sed -n '1,2p')" = "$(printf 'tree %s\nparent %s\n' "$source_tree" "$parent")"
git update-index --refresh
git diff --exit-code --stat HEAD --
withmain git read-tree -m -u "$substrate" "$main"
test "$(withmain git write-tree)" = "$main_tree"
withmain git apply --check --index "$stage/work.patch"
withmain git apply --index "$stage/work.patch"
test "$(withmain git write-tree)" = "$source_tree"
withmain git diff --quiet "$source_head" --
printf 'W9_BOUND %s tree=%s parent=%s baseline=%s baseline_tree=%s\n' "$source_head" "$source_tree" "$parent" "$main" "$main_tree" | tee "$out/identity"
cp "$stage"/{checks.sh,old-tab.multiprocess.e2e.ts} "$out/"

candidate=$PWD
for root in "$RT_SECOND_ROOT" "$candidate"; do
  (cd "$root" && /work/bin/rt-npm-cache bun install --frozen-lockfile && cd packages/dispatch && bun run build:contracts && env DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest)
done
main_dist=$RT_SECOND_ROOT/packages/dispatch/web/dist
candidate_dist=$candidate/packages/dispatch/web/dist
cd packages/dispatch
cp "$stage/old-tab.multiprocess.e2e.ts" e2e/old-tab.multiprocess.e2e.ts
status=0
cmd=(bun x --no-install playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --project=chromium e2e/old-tab.multiprocess.e2e.ts --output="$out/old-tab")
printf 'NAV_COMMAND old-tab ' | tee "$out/commands"
printf '%q ' env DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WEB_DIST="$candidate_dist" DISPATCH_E2E_WEB_DIST_B="$main_dist" "${cmd[@]}" | tee -a "$out/commands"
printf '\n' | tee -a "$out/commands"
env DATABASE_URL="${LEGION_TEST_PG_DSN:?}" DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WEB_DIST="$candidate_dist" DISPATCH_E2E_WEB_DIST_B="$main_dist" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/old-tab.json" "${cmd[@]}" > "$out/old-tab.log" 2>&1 || status=$?
if ! jq -e '.stats | .expected == 5 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/old-tab.json"; then status=1; fi
printf 'NAV_RESULT old-tab expected=5 exit=%s\n' "$status" | tee "$out/verdict"
withmain git diff --quiet "$source_head" --
exit "$status"
