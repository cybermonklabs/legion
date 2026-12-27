#!/usr/bin/env bash
# Scratch probe, never merged: the control that recorder4-gosrcs.sh lacked. That script found the
# same 11,962 files from the go_srcs targets with the recorder's setting off and on, and its own
# control failed (run 20261227T003049Z-ae00b736985d-b26d), because it read the outputs of a
# go_library, which are archives of one name either way, and not the library's sources.
# Here the control is the fault itself: with `cfg = _as_written` deleted from go_srcs's deps, the
# reading under the setting must differ from the reading of the unedited rule.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }

# Only the configuration's name is replaced, so a generated path stays apart from a source one.
read_files() { # <setting> <name>
  bazel cquery --config=ci --//bazel/go:record="$1" --output=files "set($(tr '\n' ' ' < "$RUNNER_TEMP/gosrcs"))" > "$RUNNER_TEMP/raw-$2" 2> "$RUNNER_TEMP/err-$2"
  local status=$?
  sed -E 's|^bazel-out/[^/]+/|bazel-out/CFG/|' "$RUNNER_TEMP/raw-$2" | sort -u > "$RUNNER_TEMP/$2"
  echo "PROBE $2: cquery exit $status, $(wc -l < "$RUNNER_TEMP/$2") files, $(grep -c '^bazel-out/' "$RUNNER_TEMP/$2") of them generated"
  if [ "$status" -ne 0 ] || [ ! -s "$RUNNER_TEMP/$2" ]; then
    echo "PROBE UNKNOWN: the reading $2 is not whole, so nothing was compared"
    grep -E '^ERROR' "$RUNNER_TEMP/err-$2" | cut -c1-400 | head -5
    exit 1
  fi
}

# Every rule that reads the Go sources of its deps, which bazel/go/as_written_check.py lists:
# go_srcs, and the three that join it, each of whose instances must report the same files with the
# setting off and on.
kinds='kind("go_srcs rule", //...) + kind("go_notices rule", //...) + kind("cipher_reference rule", //...) + kind("cipher_refusals_test rule", //...)'
bazel query "$kinds" 2>/dev/null | sort > "$RUNNER_TEMP/gosrcs"
echo "PROBE targets that read their deps' Go sources: $(wc -l < "$RUNNER_TEMP/gosrcs")"
for kind in go_srcs go_notices cipher_reference cipher_refusals_test; do
  echo "PROBE   $kind: $(bazel query "kind(\"$kind rule\", //...)" 2>/dev/null | grep -c .)"
done
test -s "$RUNNER_TEMP/gosrcs" || { echo "PROBE UNKNOWN: the query named no such target"; exit 1; }

read_files false plain
read_files true recorded
same=0
diff "$RUNNER_TEMP/plain" "$RUNNER_TEMP/recorded" > "$RUNNER_TEMP/files.diff" || same=1
echo "PROBE off against on: $(grep -c '^[<>]' "$RUNNER_TEMP/files.diff") lines differ"
head -20 "$RUNNER_TEMP/files.diff" | cut -c1-200

# A rule that declares the function-transition allowlist and no transition is refused while the
# build file loads, so the control takes both lines out: what is left is go_srcs as it was before
# cf33494c4fb, reading its deps in the configuration of whoever asked.
[ "$(grep -c '^            cfg = _as_written,$' bazel/go/srcs.bzl)" = 1 ] &&
  [ "$(grep -c '^        "_allowlist_function_transition":' bazel/go/srcs.bzl)" = 1 ] ||
  { echo "PROBE UNKNOWN: the control does not apply to bazel/go/srcs.bzl"; exit 1; }
sed -i -e '/^            cfg = _as_written,$/d' -e '/^        "_allowlist_function_transition":/d' bazel/go/srcs.bzl
read_files false mutated-plain
read_files true mutated
live=1
diff "$RUNNER_TEMP/recorded" "$RUNNER_TEMP/mutated" > "$RUNNER_TEMP/control.diff" && live=0
echo "PROBE control, no transition: $(grep -c '^[<>]' "$RUNNER_TEMP/control.diff") lines differ from the unedited rule under the setting"
head -10 "$RUNNER_TEMP/control.diff" | cut -c1-200
quiet=1
diff "$RUNNER_TEMP/plain" "$RUNNER_TEMP/mutated-plain" > /dev/null || quiet=0
echo "PROBE verdict: same=$([ $same = 0 ] && echo yes || echo no) control-fires=$live edit-alone-quiet=$quiet"
[ "$same" = 0 ] && [ "$live" = 1 ] && [ "$quiet" = 1 ]
