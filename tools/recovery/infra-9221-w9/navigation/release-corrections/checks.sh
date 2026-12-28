#!/usr/bin/env bash
set -euo pipefail
stage=$1
out=/work/w9-fixture
mkdir -p "$out"
substrate=4c2813e03b932b852fa8c0be23c2fde8da45b747
main=9cfd531a9788ef5fe31202c9890291a51169d6d4
main_tree=fcf71f64c9d1dc07695d0a750bfbcf015be05f46
source_head=979b22e8abb62722c2699f39fcf145b039aec93c
parent=b77468128bae9ed85084b9c10f364914ac9e044b
source_tree=c5a81813fa6f98ab7092aa316930cf9c9ba3801a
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
printf '%s  %s\n' 7e3518264b9dfa5734edfacc663093e66c22af54142d5f428bb2317de034737c "$stage/work.patch" | sha256sum --check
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
recordings=$out/recordings
stubcmd=(bun x --no-install playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --project=stub e2e/nav-column.stub.e2e.ts -g 'drawer at 1024')
printf 'NAV_COMMAND record-1024 ' >> "$out/commands"
printf '%q ' env DISPATCH_E2E_STUB_RECORD=1 DISPATCH_E2E_STUB_RECORDINGS="$recordings" "${stubcmd[@]}" --output="$out/record-1024" >> "$out/commands"
printf '\n' >> "$out/commands"
record_status=0
env DATABASE_URL="${LEGION_TEST_PG_DSN:?}" DISPATCH_E2E_STUB_RECORD=1 DISPATCH_E2E_STUB_RECORDINGS="$recordings" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/record-1024.json" "${stubcmd[@]}" --output="$out/record-1024" > "$out/record-1024.log" 2>&1 || record_status=$?
if ! jq -e '.stats | .expected == 1 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/record-1024.json"; then record_status=1; fi
printf 'NAV_RESULT record-1024 expected=1 exit=%s\n' "$record_status" | tee -a "$out/verdict"
if ((record_status)); then
  status=1
else
  harpath=stub/nav-column/navigation-sizes-counts-keyboard-hints-and-drawer-at-1024
  har=$recordings/$harpath.har
  scene=$recordings/$harpath.scene.json
  committed=e2e/__recordings__/$harpath.har
  planner='/api/v1/agents/states?id=019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01'
  states='[.log.entries[] | select(.request.method == "GET" and (.request.url | endswith($query)) and .response.status == 200)] | length == $count'
  jq -e --arg query "$planner" --argjson count 0 "$committed"
  jq -e --arg query "$planner" --argjson count 1 "$har"
  jq -e --arg query "$planner&id=019a1c02-1e9c-7b3b-9f74-3b6c0d3e4f02" --argjson count 1 "$har"
  cmp "$scene" "e2e/__recordings__/$harpath.scene.json"
  sha256sum "$committed" "$har" | tee "$out/har-sha256"
  wc -c "$committed" "$har" | tee "$out/har-bytes"
  diff_status=0
  diff -u --label "$committed" --label "$committed" "$committed" "$har" > "$out/recording.diff" || diff_status=$?
  test "$diff_status" = 1
  printf 'NAV_COMMAND replay-1024 ' >> "$out/commands"
  printf '%q ' env DISPATCH_E2E_STUB_RECORDINGS="$recordings" "${stubcmd[@]}" --output="$out/replay-1024" >> "$out/commands"
  printf '\n' >> "$out/commands"
  replay_status=0
  env DISPATCH_E2E_STUB_RECORDINGS="$recordings" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/replay-1024.json" "${stubcmd[@]}" --output="$out/replay-1024" > "$out/replay-1024.log" 2>&1 || replay_status=$?
  if ! jq -e '.stats | .expected == 1 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/replay-1024.json"; then replay_status=1; fi
  printf 'NAV_RESULT replay-1024 expected=1 exit=%s\n' "$replay_status" | tee -a "$out/verdict"
  if ((replay_status)); then status=1; fi
fi
withmain git diff --quiet "$source_head" --
exit "$status"
