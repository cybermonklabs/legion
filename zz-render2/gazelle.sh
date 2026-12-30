#!/usr/bin/env bash
set -euo pipefail
bazel_dir=$(mktemp -d)
curl -fsSL --retry 3 --max-time 300 -o "$bazel_dir/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64
printf '%s  %s\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa "$bazel_dir/bazel" | sha256sum -c -
chmod +x "$bazel_dir/bazel"
"$bazel_dir/bazel" --output_user_root="$bazel_dir/root" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle
"$bazel_dir/bazel" --output_user_root="$bazel_dir/root" --host_jvm_args=-Xmx1536m shutdown
# main 05735efc has these two itself; it repaired them later.
git diff --exit-code -- '**/BUILD.bazel' ':!packages/envoy/internal/dispatch/api/BUILD.bazel' ':!packages/envoy/scripts/BUILD.bazel'
printf 'GAZELLE leaves no BUILD diff at %s\n' "$(git rev-parse HEAD)"
