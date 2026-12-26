#!/usr/bin/env bash
# Scratch, never merged: what the new cquery adds to the CI step over the query it replaces, after Bazel
# analysed the targets of a real pull request as its job does.
set -euo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
# The heap of CI's job (home-rc.sh).
bazel() { "$RUNNER_TEMP/bazel" --host_jvm_args=-Xmx4g "$@"; }
target=//packages/envoy/internal/cistore:cistore_test
flags=(--config=ci --skip_incompatible_explicit_targets --nobuild_runfile_links --jobs=64)
edges=(--transitions=lite --notool_deps --noimplicit_deps --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto)
out=$RUNNER_TEMP/out
mkdir -p "$out"

took() {
  local name=$1 start end code=0; shift
  start=$(date +%s%N)
  "$@" > "$out/o" 2> "$out/e" || code=$?
  end=$(date +%s%N)
  echo "COST $name: $(((end - start) / 1000000)) ms, exit $code, $(wc -c < "$out/o") bytes; $(grep -oE 'discarding analysis cache|[0-9]+ targets configured|Analyzed .*' "$out/e" | tr '\n' ';' | cut -c1-200)"
}
query() { bazel --noblock_for_lock query "kind('go_library|go_test', deps($target))" --output=streamed_jsonproto; }
cquery() { bazel --noblock_for_lock cquery --config=ci --nobuild_runfile_links "${edges[@]}" "kind(rule, deps($target))"; }
analyse() {
  bazel build "${flags[@]}" --nobuild --target_pattern_file=scripts/pr-patterns.txt --build_tag_filters=-manual 2>&1 | tail -2 | cut -c1-200 || true
  bazel test "${flags[@]}" --nobuild --target_pattern_file=scripts/pr-patterns.txt --build_tests_only --test_tag_filters=-manual --test_size_filters=small \
    --test_timeout=60,300,900,4200 2>&1 | tail -2 | cut -c1-200 || true
}
echo "COST targets of the pull request: $(wc -l < scripts/pr-patterns.txt)"
for first in cquery query cquery query; do
  second=query; [ "$first" = cquery ] || second=cquery
  bazel shutdown
  analyse
  echo "COST -- a server that analysed the pull request, $first first"
  took "$first, first" "$first"
  took "$second, second" "$second"
  took "$first, again" "$first"
  took "$second, again" "$second"
done
