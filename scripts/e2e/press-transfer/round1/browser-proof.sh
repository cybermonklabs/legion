set -euo pipefail
out=/work/task29-exact-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == "$base" ]]
printf '%s  %s\n' "$patch_sha" "$RT_INPUTS/source.patch" | sha256sum -c -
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
    packages/dispatch/web/src/features/margin/card-stack.ts \
    packages/dispatch/browser-groups.bzl packages/dispatch/BUILD.bazel
}
if [[ $arm == shards ]]; then
  /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
  source .github/scripts/ci-tools.sh
  [[ $(ci_tools_field bazel version) == $(<.bazelversion) ]]
  bazel_bin="$RUNNER_TEMP/bazel"
  ci_tools_fetch bazel "$bazel_bin"
  chmod +x "$bazel_bin"
  printf '%s  %s\n' "$(ci_tools_digest bazel)" "$bazel_bin" | sha256sum -c -
  sha256sum "$bazel_bin" | tee "$out/bazel-binary.sha256"
  common_labels=(//packages/dispatch:e2e_full_shard_1002 //packages/dispatch:e2e_full_shard_2059 //packages/dispatch:e2e_full_shard_2060)
  collect() {
    local phase=$1 sha=$2 status=0 receipt=0
    shift 2
    local dir="$out/$phase"
    mkdir "$dir"
    record_input > "$dir/files.sha256"
    local startup=("$bazel_bin" --output_user_root="$RUNNER_TEMP/bazel-output" --host_jvm_args=-Xmx2816m)
    local options=(--config=ci --nocache_test_results --keep_going --jobs=64 --local_resources=cpu=4
      "--repository_cache=$RUNNER_TEMP/bazel-repository-cache" "--build_metadata=COMMIT_SHA=$sha"
      "--build_event_json_file=$dir/bep.json" --nobuild_event_json_file_path_conversion)
    printf '%q ' env -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS "LEGION_BASE_SHA=$base" \
      "${startup[@]}" test "${options[@]}" "$@" > "$dir/command.txt"
    printf '\n' >> "$dir/command.txt"
    env -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS LEGION_BASE_SHA="$base" \
      "${startup[@]}" test "${options[@]}" "$@" 2>&1 | tee "$dir/bazel.log" || status=$?
    python3 "$out/collect-shards.py" "$dir" "$PWD/packages/dispatch" 2>&1 | tee "$dir/receipts.log" || receipt=$?
    printf 'Bazel exit=%s\nReceipts exit=%s\n' "$status" "$receipt" | tee "$dir/status.txt"
    (( status == 0 && receipt == 0 ))
  }
  result=0
  collect main "$base" "${common_labels[@]}" || result=1
  apply_candidate
  collect candidate "$input_commit" "${common_labels[@]}" //packages/dispatch:e2e_full_shard_1074 || result=1
  python3 "$out/collect-shards.py" "$out" compare 2>&1 | tee "$out/compare.log" || result=1
  printf 'Shards exit=%s\n' "$result" | tee "$out/status.txt"
  exit "$result"
fi

[[ $arm == paired ]]
apply_candidate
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
originals=(web/src/features/margin/ThreadList.tsx web/src/features/margin/card-stack.ts)
for source_file in "${originals[@]}"; do
  original="packages/dispatch/$source_file"
  control_blob=$(git rev-parse "$base:$original")
  git show "$base:$original" > "$source_file"
  [[ $(git hash-object --no-filters -- "$source_file") == "$control_blob" ]]
  printf 'Control production file %s at blob %s\n' "$original" "$control_blob"
done | tee "$out/control-source.txt"
build_web control-build-products.sha256
if ! check_red; then
  printf 'Negative control evidence gate failed\n' | tee "$out/status.txt"
  exit 1
fi
for source_file in "${originals[@]}"; do
  original="packages/dispatch/$source_file"
  candidate_blob=$(git rev-parse "$expected_tree:$original")
  git show "$expected_tree:$original" > "$source_file"
  [[ $(git hash-object --no-filters -- "$source_file") == "$candidate_blob" ]]
  printf 'Candidate production file %s at blob %s\n' "$original" "$candidate_blob"
done | tee "$out/candidate-source.txt"
sed "s|  packages/dispatch/|  |" "$out/tested-files.sha256" | sha256sum -c -
result=0
build_web build-products.sha256
browser chromium --project=chromium e2e/margin.e2e.ts e2e/deep-links.e2e.ts \
  -g "$pointer|$late_asks|$press_ending|$fallback|$ordinary|$margin_reads|$margin_service|$held_link|$placed_link${touch_selector:+|$touch_selector}${extra_chromium:+|$extra_chromium}" || result=1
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
bun run test:web web/src/features/margin/ThreadList.test.tsx web/src/features/margin/MarginSheet.test.tsx \
  web/src/features/margin/Margin.landing.test.tsx 2>&1 | tee "$out/margin-unit.log" || result=1
env NODE_OPTIONS=--max-old-space-size=4096 bun x --no-install tsc -b e2e/tsconfig.json \
  2>&1 | tee "$out/typecheck.log" || result=1
bun x --no-install biome check web/src/features/margin/ThreadList.tsx \
  web/src/features/margin/card-stack.ts e2e/margin.e2e.ts 2>&1 | tee "$out/biome.log" || result=1
printf 'Proof exit=%s\n' "$result" | tee "$out/status.txt"
exit "$result"
