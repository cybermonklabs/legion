#!/usr/bin/env bash
# Scratch probe, never merged. $1 is the base commit an ordinary test's action is compared with.
# The tools tests under the setting are in recorder4-tools.sh, since they crashed Bazel beside this.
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
' || { echo "PROBE aquery failed for $label"; grep ERROR "$RUNNER_TEMP/aquery.err" | cut -c1-400 | head -5; }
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
  echo "PROBE the ordinary actions differ"; cut -c1-400 "$RUNNER_TEMP/actions.diff" | head -60
fi
# The control: the same reading does move where the setting is on, so an identical reading can fail.
echo "PROBE control: the test action of one of them under the setting, against its line at the head"
bazel aquery --config=ci --//bazel/go:record=true --output=text "mnemonic('TestRunner', $w:part_test)" 2>/dev/null > "$RUNNER_TEMP/part-setting"
bazel aquery --config=ci --output=text "mnemonic('TestRunner', $w:part_test)" 2>/dev/null > "$RUNNER_TEMP/part-plain"
if diff <(grep -v ActionKey "$RUNNER_TEMP/part-plain") <(grep -v ActionKey "$RUNNER_TEMP/part-setting") > "$RUNNER_TEMP/part.diff"; then
  echo "PROBE control FAILED: the setting moves no line of the test action"
else
  echo "PROBE control: the setting moves $(grep -c '^[<>]' "$RUNNER_TEMP/part.diff") lines of it"
  grep -E '^[<>].*(LEGION_RECORD|recorded|Environment)' "$RUNNER_TEMP/part.diff" | cut -c1-300 | head -12
fi
echo "PROBE the runfiles of one of them under the setting"
bazel aquery --config=ci --//bazel/go:record=true --include_file_write_contents --output=text "mnemonic('SourceSymlinkManifest', $w:part_test)" 2>/dev/null |
  python3 -c 'import base64,re,sys; [print(t[:200]) for l in sys.stdin for m in [re.match(r"\s*FileWriteContents: \[(.*)\]", l)] if m for t in base64.b64decode(m.group(1)).decode().splitlines() if ".recorded" in t]' | head -5
