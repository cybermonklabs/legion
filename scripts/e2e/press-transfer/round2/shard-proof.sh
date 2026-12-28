set -euo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
source .github/scripts/ci-tools.sh
[[ $(ci_tools_field bazel version) == $(<.bazelversion) ]]
bazel_bin="$RUNNER_TEMP/bazel"
ci_tools_fetch bazel "$bazel_bin"
chmod +x "$bazel_bin"
printf '%s  %s\n' "$(ci_tools_digest bazel)" "$bazel_bin" | sha256sum -c -
sha256sum "$bazel_bin" | tee "$out/bazel-binary.sha256"
common_labels=(//packages/dispatch:e2e_full_shard_1002 //packages/dispatch:e2e_full_shard_2059 //packages/dispatch:e2e_full_shard_2060)
collect_shards() {
  local phase=$1 sha=$2 status=0 receipt=0
  shift 2
  local dir="$out/$phase"
  mkdir "$dir" || return 1
  record_input > "$dir/files.sha256" || return 1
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
if [[ $base != fb444f57a8bf0f2f2112f0d6154838fb609f605e ]]; then
  collect_shards main "$base" "${common_labels[@]}" || result=1
else
  printf 'ReusedMain=%s\nBaselineRun=20261228T190507Z-fb444f57a8bf-7563\n' "$base" | tee "$out/main-comparison.txt"
fi
apply_candidate
collect_shards candidate "$input_commit" "${common_labels[@]}" //packages/dispatch:e2e_full_shard_1074 || result=1
printf 'Shards exit=%s\n' "$result" | tee "$out/status.txt"
exit "$result"
