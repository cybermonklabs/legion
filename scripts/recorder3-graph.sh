#!/usr/bin/env bash
# Scratch probe, never merged. $1 is the base commit an ordinary test's action is compared with.
set -uo pipefail
base=$1
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
head=$(git rev-parse HEAD)
c=//packages/envoy/internal/cistore w=//bazel/go/testdata/wrapped
ordinary=($c:cistore_test $c:cistore_test_shard_2 $w:plain_test $w:service_pipeline_test $w:shared_part_tools_test $w:part_test)

actions() {
  for label in "${ordinary[@]}"; do
    echo "== $label"
    bazel aquery --config=ci --include_file_write_contents --output=text \
      "mnemonic('TestRunner|SourceSymlinkManifest|RepoMappingManifest', $label)" 2>"$RUNNER_TEMP/aquery.err" | grep -v 'ActionKey:' ||
      { echo "PROBE aquery failed for $label"; tail -5 "$RUNNER_TEMP/aquery.err"; }
  done
}
echo "PROBE inventory"
BAZEL=$RUNNER_TEMP/bazel bash bazel/test-inventory.sh > "$RUNNER_TEMP/inventory.log" 2>&1
echo "PROBE inventory exit $?"
tail -25 "$RUNNER_TEMP/inventory.log"

actions > "$RUNNER_TEMP/actions-head"
git fetch -q --no-tags origin "$base" && git checkout -q "$base" || { echo "PROBE no base"; exit 1; }
actions > "$RUNNER_TEMP/actions-base"
git checkout -q "$head"
echo "PROBE action lines: base $(wc -l < "$RUNNER_TEMP/actions-base") head $(wc -l < "$RUNNER_TEMP/actions-head"), test actions: $(grep -c 'Mnemonic: TestRunner' "$RUNNER_TEMP/actions-base") $(grep -c 'Mnemonic: TestRunner' "$RUNNER_TEMP/actions-head")"
if diff "$RUNNER_TEMP/actions-base" "$RUNNER_TEMP/actions-head" > "$RUNNER_TEMP/actions.diff"; then
  echo "PROBE the ordinary actions are identical"
else
  echo "PROBE the ordinary actions differ"; cut -c1-1500 "$RUNNER_TEMP/actions.diff" | head -60
fi
echo "PROBE control: the same comparison under the record setting"
bazel aquery --config=ci --//bazel/go:record=true --include_file_write_contents --output=text \
  "mnemonic('TestRunner|SourceSymlinkManifest', $w:part_test)" 2>/dev/null | grep -o '[^ ]*\.recorded' | sort | uniq -c

echo "PROBE every go_test_binary compiled for recording"
bazel query 'kind("go_test_binary rule", //packages/... + //tools/... + //bazel/...)' 2>/dev/null > "$RUNNER_TEMP/binaries"
wc -l < "$RUNNER_TEMP/binaries"
bazel build --config=ci --//bazel/go:record=true -k --output_groups=compilation_outputs --target_pattern_file="$RUNNER_TEMP/binaries" > "$RUNNER_TEMP/compile.log" 2>&1
echo "PROBE compile exit $?"
grep -E 'ERROR|error:|\.go:[0-9]+:[0-9]+:' "$RUNNER_TEMP/compile.log" | cut -c1-400 | sort -u | head -60
tail -5 "$RUNNER_TEMP/compile.log" | cut -c1-300

echo "PROBE the Go tests of tools under the setting"
bazel query 'attr(tags, "go-case-cap", tests(//tools/...)) except attr(tags, "manual|external|requires-docker", tests(//tools/...))' 2>/dev/null > "$RUNNER_TEMP/tools"
wc -l < "$RUNNER_TEMP/tools"
bazel test --config=ci --//bazel/go:record=true -k --nozip_undeclared_test_outputs --target_pattern_file="$RUNNER_TEMP/tools" > "$RUNNER_TEMP/tools.log" 2>&1
echo "PROBE tools exit $?"
grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|SKIPPED)|^Executed|ERROR' "$RUNNER_TEMP/tools.log" | cut -c1-200
logs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
echo "PROBE run files"
find -L "$logs/tools" -path '*reuse/run.json' -exec cat {} + | sort | uniq -c | sort -rn | head -80
