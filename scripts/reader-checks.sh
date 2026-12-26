#!/usr/bin/env bash
# Scratch, never merged: the small tests of the root, lint, tools and bazel packages that a changed file reaches.
set -euo pipefail
base=b4550a4ff1c96e4835065abfb275d4aaed17af6f
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
rm -f tools/testkeys/proof_test.go
bazel() { "$RUNNER_TEMP/bazel" --host_jvm_args=-Xmx8g "$@"; }
mapfile -t files < <(git diff --name-only --diff-filter=d "$base" HEAD | grep -vE '^scripts/(reader|pr-patterns)|proof_test.go')
printf 'CHECKS changed %s\n' "${files[@]}"
labels=()
for f in "${files[@]}"; do
  dir=$(dirname "$f")
  until [ "$dir" = . ] || [ -f "$dir/BUILD.bazel" ]; do dir=$(dirname "$dir"); done
  if [ "$dir" = . ]; then labels+=("//:$f"); else labels+=("//$dir:${f#"$dir"/}"); fi
done
universe='//:all + //lint/... + //tools/... + //bazel/...'
bazel query --keep_going "tests(rdeps($universe, set(${labels[*]}))) except attr(tags, manual, $universe)" > "$RUNNER_TEMP/tests" 2> "$RUNNER_TEMP/err" || tail -5 "$RUNNER_TEMP/err"
echo "CHECKS $(wc -l < "$RUNNER_TEMP/tests") tests reach a changed file"
bazel test --config=ci --test_size_filters=small --target_pattern_file="$RUNNER_TEMP/tests" 2>&1 | grep -E 'PASSED|FAILED|TIMEOUT|NO STATUS|ERROR|FAIL|Executed|^\+|^-' | cut -c1-300
