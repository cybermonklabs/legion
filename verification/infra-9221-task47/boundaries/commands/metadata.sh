#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/old-behavior.patch" && git apply  --numstat -z "$RT_INPUTS/old-behavior.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fc9457875a10f05c973c620934dcd6bc5c30fefb || exit 92
git apply  "$RT_INPUTS/corrected.patch" && git apply  --numstat -z "$RT_INPUTS/corrected.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c951ef6016731613c2afd7371061aa51a758a49e || exit 92
tmp=$(mktemp -d) || exit 88
curl -qfsSL --max-time 120 -o "$tmp/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 && echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $tmp/bazel" | sha256sum -c - && install -m 0755 "$tmp/bazel" "$tmp/bazel-run" || exit 89
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 90
"$tmp/bazel-run" --host_jvm_args=-Xmx3g run --config=ci --jobs=5 --local_resources=memory=6144 //:gazelle || exit 91
git diff --exit-code -- ':(glob)**/BUILD.bazel' || exit 92
env LEGION_BASE_SHA=442ad5d6019c02793e527c4b37e4e3efaafeb2f0 "$tmp/bazel-run" --host_jvm_args=-Xmx3g test --config=ci --jobs=5 --local_resources=memory=6144 --nocache_test_results --test_output=errors //:gazelle_test //packages/envoy/internal/dispatch/api:api_artifact_cursor_test
