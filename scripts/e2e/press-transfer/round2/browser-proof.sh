set -euo pipefail
out=/work/task29-exact-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == "$base" ]]
printf '%s  %s\n' "$patch_sha" "$RT_INPUTS/source.patch" | sha256sum -c -
if [[ $arm == paired ]]; then
  printf '%s  %s\n' "$prior_sha" "$RT_INPUTS/prior-thread-list.tsx" | sha256sum -c -
  [[ $(git hash-object --no-filters -- "$RT_INPUTS/prior-thread-list.tsx") == "$prior_blob" ]]
  printf '%s  %s\n' "$prior_tab_sha" "$RT_INPUTS/prior-comments-tab.tsx" | sha256sum -c -
  [[ $(git hash-object --no-filters -- "$RT_INPUTS/prior-comments-tab.tsx") == "$prior_tab_blob" ]]
  printf '%s  %s\n' "$prior_stack_sha" "$RT_INPUTS/prior-card-stack.ts" | sha256sum -c -
  [[ $(git hash-object --no-filters -- "$RT_INPUTS/prior-card-stack.ts") == "$prior_stack_blob" ]]
  printf 'PriorCandidate=%s\nPriorThreadListBlob=%s\nPriorThreadListSHA256=%s\n' \
    "$prior_commit" "$prior_blob" "$prior_sha" | tee "$out/prior-input.txt"
  printf 'PriorCommentsTabBlob=%s\nPriorCommentsTabSHA256=%s\n' "$prior_tab_blob" "$prior_tab_sha" | tee -a "$out/prior-input.txt"
  printf 'PriorCardStackBlob=%s\nPriorCardStackSHA256=%s\n' "$prior_stack_blob" "$prior_stack_sha" | tee -a "$out/prior-input.txt"
fi
printf 'Base=%s\nInput=%s\nTestedTree=%s\nPatchSHA256=%s\n' "$base" "$input_commit" "$expected_tree" "$patch_sha" | tee "$out/source.txt"
printf 'Job=%s\nJobUID=%s\nPod=%s\nPodUID=%s\nImage=%s\n' "$PROOF_JOB_NAME" "$PROOF_JOB_UID" "$PROOF_POD_NAME" "$PROOF_POD_UID" "$PROOF_IMAGE" | tee "$out/worker.txt"
index="$out/input.index"
GIT_INDEX_FILE="$index" git read-tree "$base"
GIT_INDEX_FILE="$index" git apply --cached "$RT_INPUTS/source.patch"
[[ $(GIT_INDEX_FILE="$index" git write-tree) == "$expected_tree" ]]
changed_paths=$(GIT_INDEX_FILE="$index" git diff --cached --name-only "$base")
[[ -n $changed_paths ]]
mapfile -t changed <<< "$changed_paths"
printf '%s\n' "$changed_paths" | tee "$out/changed-files.txt"
for path in "${changed[@]}"; do
  before=$(git rev-parse "$base:$path")
  [[ $(git hash-object --no-filters -- "$path") == "$before" ]]
done
apply_candidate() {
  GIT_INDEX_FILE="$index" git checkout-index --force -- "${changed[@]}"
  for path in "${changed[@]}"; do
    after=$(git rev-parse "$expected_tree:$path")
    [[ $(git hash-object --no-filters -- "$path") == "$after" ]] || return 1
  done
}
record_input() {
  sha256sum packages/dispatch/e2e/margin.e2e.ts packages/dispatch/e2e/deep-links.e2e.ts \
    packages/dispatch/web/src/features/margin/ThreadList.tsx \
    packages/dispatch/web/src/features/margin/CommentsTab.tsx \
    packages/dispatch/web/src/features/margin/card-stack.ts \
    packages/dispatch/browser-groups.bzl packages/dispatch/BUILD.bazel
}
if [[ $arm == shards ]]; then
  source "$out/shard-proof.sh"
fi
[[ $arm == paired ]]
apply_candidate
sha256sum packages/dispatch/e2e/margin.e2e.ts packages/dispatch/e2e/deep-links.e2e.ts > "$out/successor-tests.sha256"
record_input | tee "$out/tested-files.sha256"
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
pushd packages/envoy
 env GOMEMLIMIT=2900MiB GOMAXPROCS=2 go build -p 1 -tags testhooks -o ./dispatch-e2e ./cmd/dispatch
popd
pushd packages/dispatch
bun run build:contracts
pointer='a margin press opens its comment when marks arrive before release'
late_asks='a margin press opens its comment when asks arrive before release'
press_ending='margin placement resumes after'
fallback='the keyboard opens an anchored margin comment while its mark is unavailable'
ordinary='an anchored margin comment aligns to its mark without a press'
margin_reads='the Spec margin reads its thread and replies without downloading unanchored comments'
margin_service='a comment a verified service token wrote names its service account in the margin'
held_link='a press in the document while a comment link is still landing does not end the hold'
placed_link='a desktop document item link shows its far-away card and its quote'
touch_selector='a margin touch opens its comment when marks arrive before release'
touch_failure='the pressed comment remains under the touch as its mark arrives'
late_replies_title=$(jq -er .title "$out/late-replies-check.json")
late_replies_filter=$(printf '%s' "$late_replies_title" | sed 's/[][(){}.^$*+?|\\]/\\&/g')
late_replies_filter+='$'
chromium_count=$(jq -er .chromium_count "$out/late-replies-check.json")
verify_spec_blobs() {
  sed 's|  packages/dispatch/|  |' "$out/successor-tests.sha256" | sha256sum -c -
}
browser() {
  local label=$1
  shift
  local -a cmd=(env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS -u DISPATCH_E2E_SIGNIN
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin "PLAYWRIGHT_JSON_OUTPUT_FILE=$out/$label.json"
    bun x --no-install playwright test --config=e2e/playwright.config.ts --workers=1 --retries=0
    --reporter=line,json "--output=$out/$label" --trace=on "$@")
  printf '%q ' "${cmd[@]}" > "$out/$label.command.txt"
  printf '\n' >> "$out/$label.command.txt"
  "${cmd[@]}" 2>&1 | tee "$out/$label.log"
}
build_web() {
  bun run build:web:test
  sha256sum ../envoy/dispatch-e2e web/dist/index.html | tee "$out/$1"
}
check_red() {
  local status=0
  local filter="$pointer|$fallback${touch_selector:+|$touch_selector}"
  browser red --project=chromium e2e/margin.e2e.ts -g "$filter" || status=$?
  printf 'Playwright exit=%s\n' "$status" | tee "$out/red-status.txt"
  [[ $status == 1 ]] || return 1
  jq -e --arg pointer "$pointer" --arg fallback "$fallback" --arg touch "$touch_selector" --arg failure "$touch_failure" '
    def rows: [.. | objects | select(has("tests") and has("title"))];
    def only_result: [.tests[].results[]] | if length == 1 then .[0] else error("wrong attempt count") end;
    def expected_failure($title; $failure):
      [rows[] | select(.title | startswith($title)) | only_result] |
      length == 1 and (.[0] | .status == "failed" and (.error.message | contains($failure)));
    def displaced($title):
      [rows[] | select(.title | startswith($title)) | only_result | .attachments[] |
        select(.name == "margin pointer sequence") | (.body | @base64d | fromjson) |
        select(.atRelease.expanded == "false" and .atRelease.threadAtPointer != .pressed
               and ((.atRelease.cardY - .markY) | fabs) < 8)] | length == 1;
    (.errors | length) == 0 and (.stats | .unexpected == (if $touch == "" then 1 else 2 end)
      and .expected == 1 and .skipped == 0 and .flaky == 0)
    and expected_failure($pointer; "the first release opens the pressed comment")
    and displaced($pointer)
    and ([rows[] | select(.title == $fallback) | only_result | select(.status == "passed")] | length == 1)
    and (if $touch == "" then true else expected_failure($touch; $failure) and displaced($touch) end)
  ' "$out/red.json"
}
verify_candidate_file() {
  local path=$1
  local blob
  blob=$(git rev-parse "$expected_tree:packages/dispatch/$path")
  [[ $(git hash-object --no-filters -- "$path") == "$blob" ]]
}
restore_candidate_file() {
  local path=$1
  git show "$expected_tree:packages/dispatch/$path" > "$path"
  verify_candidate_file "$path"
  printf 'Candidate production file %s at blob %s\n' "$path" "$(git hash-object --no-filters -- "$path")"
}
thread_list=web/src/features/margin/ThreadList.tsx
comments_tab=web/src/features/margin/CommentsTab.tsx
card_stack=web/src/features/margin/card-stack.ts
originals=("$thread_list" "$comments_tab" "$card_stack")
for source_file in "${originals[@]}"; do
  original="packages/dispatch/$source_file"
  control_blob=$(git rev-parse "$base:$original")
  git show "$base:$original" > "$source_file"
  [[ $(git hash-object --no-filters -- "$source_file") == "$control_blob" ]]
  printf 'Control production file %s at blob %s\n' "$original" "$control_blob"
done | tee "$out/control-source.txt"
verify_spec_blobs
build_web control-build-products.sha256
if ! check_red; then
  printf 'Negative control evidence gate failed\n' | tee "$out/status.txt"
  exit 1
fi
cp "$RT_INPUTS/prior-thread-list.tsx" "$thread_list"
[[ $(git hash-object --no-filters -- "$thread_list") == "$prior_blob" ]]
printf 'Prior candidate production file %s at blob %s\n' "$thread_list" "$prior_blob" | tee "$out/prior-control-source.txt"
cp "$RT_INPUTS/prior-comments-tab.tsx" "$comments_tab"
[[ $(git hash-object --no-filters -- "$comments_tab") == "$prior_tab_blob" ]]
printf 'Prior candidate production file %s at blob %s\n' "$comments_tab" "$prior_tab_blob" | tee -a "$out/prior-control-source.txt"
cp "$RT_INPUTS/prior-card-stack.ts" "$card_stack"
[[ $(git hash-object --no-filters -- "$card_stack") == "$prior_stack_blob" ]]
printf 'Prior candidate production file %s at blob %s\n' "$card_stack" "$prior_stack_blob" | tee -a "$out/prior-control-source.txt"
verify_spec_blobs
build_web prior-control-build-products.sha256
prior_status=0
browser prior-red --project=chromium e2e/margin.e2e.ts -g "$late_replies_filter" || prior_status=$?
printf 'Playwright exit=%s\n' "$prior_status" | tee "$out/prior-red-status.txt"
if [[ $prior_status != 1 ]] || ! bash "$out/check-late-replies.sh" "$out" prior-red; then
  printf 'Prior-candidate late-replies control did not reproduce the specified release failure\n' | tee "$out/status.txt"
  exit 1
fi
restore_candidate_file "$thread_list" | tee "$out/candidate-source.txt"
restore_candidate_file "$comments_tab" | tee -a "$out/candidate-source.txt"
restore_candidate_file "$card_stack" | tee -a "$out/candidate-source.txt"
verify_spec_blobs
sed "s|  packages/dispatch/|  |" "$out/tested-files.sha256" | sha256sum -c -
result=0
build_web build-products.sha256
browser chromium --project=chromium e2e/margin.e2e.ts e2e/deep-links.e2e.ts \
  -g "$pointer|$late_asks|$press_ending|$fallback|$ordinary|$margin_reads|$margin_service|$held_link|$placed_link|$touch_selector|$late_replies_filter" || result=1
browser other-engines --project=webkit --project=firefox e2e/margin.e2e.ts e2e/deep-links.e2e.ts \
  -g "$pointer|$late_asks|$held_link" || result=1
for pair in "chromium:$chromium_count" other-engines:6; do
  jq -e --argjson cases "${pair#*:}" '
    [.. | objects | select(has("tests") and has("title")) | .tests[]] as $tests |
    (.errors | length) == 0 and ($tests | length) == $cases
    and (.stats | .expected == $cases and .unexpected == 0 and .skipped == 0 and .flaky == 0)
    and all($tests[]; .status == "expected" and (.results | length) == 1 and .results[0].status == "passed")
  ' "$out/${pair%:*}.json" || result=1
done
bash "$out/check-late-replies.sh" "$out" chromium || result=1
bun run test:web web/src/features/margin/ThreadList.test.tsx web/src/features/margin/MarginSheet.test.tsx \
  web/src/features/margin/Margin.landing.test.tsx 2>&1 | tee "$out/margin-unit.log" || result=1
env NODE_OPTIONS=--max-old-space-size=4096 bun x --no-install tsc -b e2e/tsconfig.json \
  2>&1 | tee "$out/typecheck.log" || result=1
bun x --no-install biome check web/src/features/margin/ThreadList.tsx \
  web/src/features/margin/CommentsTab.tsx web/src/features/margin/card-stack.ts \
  e2e/margin.e2e.ts 2>&1 | tee "$out/biome.log" || result=1
printf 'Proof exit=%s\n' "$result" | tee "$out/status.txt"
exit "$result"
