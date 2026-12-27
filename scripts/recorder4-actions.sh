#!/usr/bin/env bash
# Scratch probe, never merged: an ordinary Go test's action at this head against the base's.
# The base tree is the run's second checkout (RT_SECOND_ROOT), so each side has a Bazel server and an
# output base of its own: checking the base out over the head's tree left the server with a repository
# rule whose files had gone, and it refused the whole analysis.
# The tools tests under the setting are in recorder4-tools.sh, since they crashed Bazel beside this.
set -uo pipefail
second=${RT_SECOND_ROOT:?the base tree, from --second-ref}
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
head=$(pwd)
c=//packages/envoy/internal/cistore w=//bazel/go/testdata/wrapped
ordinary=($c:cistore_test $c:cistore_test_shard_2 $w:plain_test $w:service_pipeline_test $w:shared_part_tools_test $w:part_test $w:pipeline_test)

# The action's own lines, and the files its runfiles manifest names, which aquery gives in base64.
# The execution root holds the output base's path, which differs between the two trees, so each line
# is read with it taken out.
actions() {
  local root=$1
  cd "$root" || return 1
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
  done | sed -E "s|/work/cache/bazel/_bazel_[a-z]+/[0-9a-f]+/|<outputbase>/|g; s|$root/|<src>/|g; s|/work/src/|<src>/|g; s|$second/|<src>/|g"
  bazel shutdown > /dev/null 2>&1
  cd "$head" || return 1
}
actions "$head" > "$RUNNER_TEMP/actions-head"
actions "$second" > "$RUNNER_TEMP/actions-base"
for side in base head; do
  echo "PROBE $side: $(wc -l < "$RUNNER_TEMP/actions-$side") lines, $(grep -c 'Mnemonic: TestRunner' "$RUNNER_TEMP/actions-$side") test actions, $(grep -c '^    _main/' "$RUNNER_TEMP/actions-$side") runfiles, $(grep -c 'LEGION_CASE_CAPS' "$RUNNER_TEMP/actions-$side") lines that give LEGION_CASE_CAPS, $(grep -c 'PROBE aquery failed' "$RUNNER_TEMP/actions-$side") labels aquery refused"
done
if [ "$(grep -c 'Mnemonic: TestRunner' "$RUNNER_TEMP/actions-base")" = 0 ]; then
  echo "PROBE UNKNOWN: the base gave no test action, so nothing was compared"
  exit 1
fi
if diff "$RUNNER_TEMP/actions-base" "$RUNNER_TEMP/actions-head" > "$RUNNER_TEMP/actions.diff"; then
  echo "PROBE the ordinary actions are identical"
else
  echo "PROBE the ordinary actions differ in $(grep -c '^[<>]' "$RUNNER_TEMP/actions.diff") lines"; cut -c1-400 "$RUNNER_TEMP/actions.diff" | head -80
fi
# The control: the same reading does move where the setting is on, so an identical reading can fail.
echo "PROBE control: the test action of one of them under the setting, against its line at the head"
bazel aquery --config=ci --//bazel/go:record=true --output=text "mnemonic('TestRunner', $w:part_test)" 2>/dev/null > "$RUNNER_TEMP/part-setting"
bazel aquery --config=ci --output=text "mnemonic('TestRunner', $w:part_test)" 2>/dev/null > "$RUNNER_TEMP/part-plain"
if diff <(grep -v ActionKey "$RUNNER_TEMP/part-plain") <(grep -v ActionKey "$RUNNER_TEMP/part-setting") > "$RUNNER_TEMP/part.diff"; then
  echo "PROBE control FAILED: the setting moves no line of the test action"
else
  echo "PROBE control: the setting moves $(grep -c '^[<>]' "$RUNNER_TEMP/part.diff") lines of it"
  grep -E '^[<>]' "$RUNNER_TEMP/part.diff" | cut -c1-300 | head -12
fi
echo "PROBE the runfiles of one of them under the setting"
bazel aquery --config=ci --//bazel/go:record=true --include_file_write_contents --output=text "mnemonic('SourceSymlinkManifest', $w:part_test)" 2>/dev/null |
  python3 -c 'import base64,re,sys; [print(t[:200]) for l in sys.stdin for m in [re.match(r"\s*FileWriteContents: \[(.*)\]", l)] if m for t in base64.b64decode(m.group(1)).decode().splitlines() if ".recorded" in t]' | head -5
