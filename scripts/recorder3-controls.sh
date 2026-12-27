#!/usr/bin/env bash
# Scratch probe, never merged: each row takes one rule out of the recorder's Bazel half and runs its tests.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
f=//tools/recordfixture w=//bazel/go/testdata/wrapped
contract=($w:declaration_test $f:recorded_as_test)
for t in recordfixture_part_test recordfixture_test recordfixture_test_shard_2 recordfixture_test_record recordfixture_test_record_shard_2; do contract+=("$f:record_contract_test_$t" "$f:record_contract_test_${t}_under_the_setting"); done
for t in pipeline_test part_test service_pipeline_test service_part_test plain_test; do contract+=("$w:record_contract_test_$t" "$w:record_contract_test_${t}_under_the_setting"); done

run() {
  bazel test --config=ci -k "$@" > "$RUNNER_TEMP/row.log" 2>&1
  echo "PROBE exit $?"
  grep -E '^//.*(FAILED|NO STATUS|TIMEOUT)|^Executed|^ERROR' "$RUNNER_TEMP/row.log" | sed 's/  */ /g' | cut -c1-260
}
row() {
  local name=$1 file=$2 old=$3 new=$4
  shift 4
  echo "PROBE == $name"
  python3 - "$file" "$old" "$new" <<'PY' || { echo "PROBE the mutation does not apply"; return; }
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
if text.count(old) != 1:
    sys.exit("the text occurs %d times in %s" % (text.count(old), path))
open(path, "w").write(text.replace(old, new))
PY
  run "$@"
  git checkout -q -- bazel tools
}
echo "PROBE == as it is"
run "${contract[@]}"
row "the file is there in every build" bazel/go/record.bzl 'recording = select({RECORD_SETTING: True, "//conditions:default": False}),' 'recording = True,' "${contract[@]}"
row "no test holds the file" bazel/go/test_pipeline.bzl 'data = merge_data(data, [":" + name + "_recorded"])' 'data = list(data)' "${contract[@]}"
row "a part takes the naming from itself" bazel/go/defs.bzl 'case_caps = case_caps,
        record_target = _record_target(name, build),
    )

_SHARED_PART_ATTRS' 'case_caps = case_caps,
        record_target = _record_target(name, common),
    )

_SHARED_PART_ATTRS' "${contract[@]}"
row "a shared part is not recorded" bazel/go/defs.bzl 'case_caps = case_caps,
        record_target = _record_target(name, build),
    )

def go_tagged_test' 'case_caps = case_caps,
    )

def go_tagged_test' "${contract[@]}"
row "the twin's binary brings no file" bazel/go/record.bzl '.merge(recorded_as))]' ')]' "${contract[@]}"
row "record = True is taken with nothing named" bazel/go/record.bzl '    if not named:' '    if False:' "${contract[@]}"
row "an ordinary test is given a variable" bazel/go/defs.bzl 'public["env"] = dict(public.get("env") or {}, GO_TEST_RUN_FROM_BAZEL = "1")' 'public["env"] = dict(public.get("env") or {}, GO_TEST_RUN_FROM_BAZEL = "1", LEGION_RECORD_TARGET = name)' "${contract[@]}"
unrewritten_old='"srcs": select({RECORD_SETTING: [":" + rewritten]} | plain["srcs"]),
        "embedsrcs": select({RECORD_SETTING: [":" + embedded]} | plain["embedsrcs"]),'
unrewritten_new='"srcs": select(plain["srcs"]),
        "embedsrcs": select(plain["embedsrcs"]),'
row "the binary records nothing: the twin" bazel/go/record.bzl "$unrewritten_old" "$unrewritten_new" --test_output=errors "$f:recordfixture_test_record"
grep -m2 'wrote no raw file' "$RUNNER_TEMP/row.log"
row "the binary records nothing: the ordinary target under the flag" bazel/go/record.bzl "$unrewritten_old" "$unrewritten_new" --test_output=errors --//bazel/go:record=true "$f:recordfixture_test"
grep -m2 'wrote no raw file' "$RUNNER_TEMP/row.log"
echo "PROBE == the same two as they are"
run "$f:recordfixture_test_record"
run --//bazel/go:record=true "$f:recordfixture_test"
