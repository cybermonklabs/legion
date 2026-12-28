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
