#!/usr/bin/env bash
# Scratch probe, never merged: every go_srcs target of the tree, and everything that holds one,
# built with the recorder's setting off and on. go_srcs reads its deps with the setting off through
# a transition, so both builds must give the same files and neither may fail.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
noise='^\[|^Analyzing|^Computing|^Loading|^INFO: (Repo|Build Event|Invocation)'

bazel query 'kind("go_srcs rule", //...)' 2>/dev/null | sort > "$RUNNER_TEMP/gosrcs"
echo "PROBE go_srcs targets: $(wc -l < "$RUNNER_TEMP/gosrcs")"
test -s "$RUNNER_TEMP/gosrcs" || { echo "PROBE UNKNOWN: the query named no go_srcs target"; exit 1; }
sed 's/^/"/;s/$/"/' "$RUNNER_TEMP/gosrcs" | tr '\n' ' ' > "$RUNNER_TEMP/set"
bazel query "rdeps(//..., set($(cat "$RUNNER_TEMP/set")), 1)" 2>/dev/null | sort > "$RUNNER_TEMP/holders"
# A go_source_tree, a build action and each test whose data holds one of them.
comm -13 "$RUNNER_TEMP/gosrcs" "$RUNNER_TEMP/holders" > "$RUNNER_TEMP/users"
echo "PROBE targets that hold a go_srcs: $(wc -l < "$RUNNER_TEMP/users")"
cat "$RUNNER_TEMP/gosrcs" "$RUNNER_TEMP/users" | sort -u > "$RUNNER_TEMP/both"
echo "PROBE analysing $(wc -l < "$RUNNER_TEMP/both") targets each way, and building the go_srcs targets and dispatch's checkout_builds"

# The first pass analyses alone: it catches a rule that refuses a generated file where it wants a
# source one, which is what broke here, and it writes no output tree. A build of both configurations
# of every holder fills the work volume: 96Gi was not enough (pod evicted, run …-bb5c).
for setting in false true; do
  bazel build --config=ci -k --nobuild --//bazel/go:record=$setting --target_pattern_file="$RUNNER_TEMP/both" > "$RUNNER_TEMP/analyse-$setting.log" 2>&1
  echo "PROBE record=$setting analysis exit $?"
  grep -v -E "$noise" "$RUNNER_TEMP/analyse-$setting.log" | grep -E '^ERROR|Build DID NOT|analysis of target' | cut -c1-400 | sort -u | head -20
  bazel build --config=ci -k --//bazel/go:record=$setting --target_pattern_file="$RUNNER_TEMP/gosrcs" > "$RUNNER_TEMP/build-$setting.log" 2>&1
  echo "PROBE record=$setting build of the go_srcs targets exit $?"
  bazel build --config=ci -k --//bazel/go:record=$setting //packages/envoy/cmd/dispatch:checkout_builds >> "$RUNNER_TEMP/build-$setting.log" 2>&1
  echo "PROBE record=$setting build of checkout_builds exit $?"
  grep -v -E "$noise" "$RUNNER_TEMP/build-$setting.log" | grep -E '^ERROR|^compilepkg:|^nogo:|Build DID NOT|Build completed' | cut -c1-400 | sort -u | head -20
  # The files each go_srcs reports, so that the two readings can be compared by name.
  # cquery takes no --target_pattern_file: with one it printed nothing, and a comparison of two
  # empty readings passed. The control below is what caught that.
  bazel cquery --config=ci --//bazel/go:record=$setting --output=files "set($(tr '\n' ' ' < "$RUNNER_TEMP/gosrcs"))" 2>"$RUNNER_TEMP/cquery-$setting.err" |
    sed -E 's|^bazel-out/[^/]+/bin/||' | sort > "$RUNNER_TEMP/files-$setting"
  echo "PROBE record=$setting files reported by the go_srcs targets: $(wc -l < "$RUNNER_TEMP/files-$setting")"
  test -s "$RUNNER_TEMP/files-$setting" || { echo "PROBE UNKNOWN: the reading is empty, so nothing was compared"; head -3 "$RUNNER_TEMP/cquery-$setting.err"; exit 1; }
done
if diff "$RUNNER_TEMP/files-false" "$RUNNER_TEMP/files-true" > "$RUNNER_TEMP/files.diff"; then
  echo "PROBE the go_srcs targets report the same files either way"
else
  echo "PROBE the files differ in $(grep -c '^[<>]' "$RUNNER_TEMP/files.diff") lines"
  cut -c1-200 "$RUNNER_TEMP/files.diff" | head -30
fi
echo "PROBE control: a rewritten package's own sources do move under the setting"
for setting in false true; do
  bazel cquery --config=ci --//bazel/go:record=$setting --output=files //packages/envoy/clock:clock 2>"$RUNNER_TEMP/clock-$setting.err" |
    sed -E 's|^bazel-out/[^/]+/bin/||' | sort > "$RUNNER_TEMP/clock-$setting"
done
diff "$RUNNER_TEMP/clock-false" "$RUNNER_TEMP/clock-true" > /dev/null &&
  echo "PROBE control FAILED: the setting moves no file of //packages/envoy/clock:clock" ||
  echo "PROBE control: the setting moves $(diff "$RUNNER_TEMP/clock-false" "$RUNNER_TEMP/clock-true" | grep -c '^[<>]') files of //packages/envoy/clock:clock"
