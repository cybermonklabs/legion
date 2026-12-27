#!/usr/bin/env bash
# Scratch probe, never merged. $1 is the base commit an ordinary test's action is compared with. Then the
# Go tests of tools run with and without the record setting.
set -uo pipefail
base=$1
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
head=$(git rev-parse HEAD)
c=//packages/envoy/internal/cistore w=//bazel/go/testdata/wrapped
ordinary=($c:cistore_test $c:cistore_test_shard_2 $w:plain_test $w:service_pipeline_test $w:service_pipeline_test_service $w:service_pipeline_test_run $w:shared_part_tools_test $w:part_test $w:pipeline_test)

# The action's own lines, and the files its runfiles manifest names, which aquery gives in base64.
actions() {
  for label in "${ordinary[@]}"; do
    echo "== $label"
    bazel aquery --config=ci --include_file_write_contents --output=text \
      "mnemonic('TestRunner|SourceSymlinkManifest|RepoMappingManifest|FileWrite', $label)" 2>"$RUNNER_TEMP/aquery.err" | python3 -c '
import base64, re, sys
for line in sys.stdin:
    if "ActionKey:" in line:
        continue
    held = re.match(r"\s*FileWriteContents: \[(.*)\]", line)
    if held:
        print("  contents:")
        for text in base64.b64decode(held.group(1)).decode(errors="replace").splitlines():
            print("    " + text)
        continue
    print(line, end="")
' || { echo "PROBE aquery failed for $label"; grep ERROR "$RUNNER_TEMP/aquery.err" | head -3; }
  done
}
actions > "$RUNNER_TEMP/actions-head"
bazel shutdown
git fetch -q --no-tags origin "$base" && git checkout -q "$base" || { echo "PROBE no base"; exit 1; }
actions > "$RUNNER_TEMP/actions-base"
bazel shutdown
git checkout -q "$head"
for side in base head; do
  echo "PROBE $side: $(wc -l < "$RUNNER_TEMP/actions-$side") lines, $(grep -c 'Mnemonic: TestRunner' "$RUNNER_TEMP/actions-$side") test actions, $(grep -c '^    _main/' "$RUNNER_TEMP/actions-$side") runfiles, $(grep -c 'LEGION_CASE_CAPS' "$RUNNER_TEMP/actions-$side") lines that give LEGION_CASE_CAPS"
done
if diff "$RUNNER_TEMP/actions-base" "$RUNNER_TEMP/actions-head" > "$RUNNER_TEMP/actions.diff"; then
  echo "PROBE the ordinary actions are identical"
else
  echo "PROBE the ordinary actions differ"; cut -c1-400 "$RUNNER_TEMP/actions.diff" | head -50
fi
echo "PROBE control: the runfiles of one of them under the setting"
bazel aquery --config=ci --//bazel/go:record=true --include_file_write_contents --output=text "mnemonic('SourceSymlinkManifest', $w:part_test)" 2>/dev/null |
  python3 -c 'import base64,re,sys; [print(t[:200]) for l in sys.stdin for m in [re.match(r"\s*FileWriteContents: \[(.*)\]", l)] if m for t in base64.b64decode(m.group(1)).decode().splitlines() if ".recorded" in t]'

bazel query 'attr(tags, "go-case-cap", tests(//tools/...)) except attr(tags, "manual|external|requires-docker", tests(//tools/...))' 2>/dev/null > "$RUNNER_TEMP/tools"
echo "PROBE Go tests of tools: $(wc -l < "$RUNNER_TEMP/tools")"
for record in false true; do
  bazel test --config=ci --//bazel/go:record=$record -k --jobs=6 --nozip_undeclared_test_outputs --target_pattern_file="$RUNNER_TEMP/tools" > "$RUNNER_TEMP/tools-$record.log" 2>&1
  echo "PROBE record=$record exit $?"
  grep -E '^//' "$RUNNER_TEMP/tools-$record.log" | grep -oE '^//[^ ]+ +(\(cached\) )?(PASSED|FAILED TO BUILD|FAILED|TIMEOUT|NO STATUS|SKIPPED|FLAKY)' | sed 's/(cached) //;s/  */ /' | sort -u > "$RUNNER_TEMP/results-$record"
  cut -d' ' -f2- "$RUNNER_TEMP/results-$record" | sort | uniq -c
  grep -E '^Executed|^ERROR' "$RUNNER_TEMP/tools-$record.log" | cut -c1-300 | head -12
done
echo "PROBE results that differ under the setting"
diff "$RUNNER_TEMP/results-false" "$RUNNER_TEMP/results-true" && echo none
grep -hE 'wrote no raw file|case cap' "$RUNNER_TEMP/tools-true.log" | sort | uniq -c | head
logs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
echo "PROBE run files $(find -L "$logs/tools" -path '*reuse/run.json' | wc -l), by exit status:"
find -L "$logs/tools" -path '*reuse/run.json' -exec cat {} + | grep -o '"exit":[0-9]*' | sort | uniq -c
