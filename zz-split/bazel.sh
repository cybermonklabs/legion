#!/usr/bin/env bash
set -euo pipefail
bazel_dir=$(mktemp -d)
curl -fsSL --retry 3 --max-time 300 -o "$bazel_dir/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64
printf '%s  %s\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa "$bazel_dir/bazel" | sha256sum -c -
chmod +x "$bazel_dir/bazel"
b() { "$bazel_dir/bazel" --output_user_root="$bazel_dir/root" --host_jvm_args=-Xmx1536m "$@"; }
b run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle
git diff --exit-code -- '**/BUILD.bazel'
printf 'GAZELLE leaves no BUILD diff at %s\n' "$(git rev-parse HEAD)"
documents=//packages/envoy/internal/dispatch/api/tests/documents
b query --output=label "$documents:edit_time_rig_test + $documents:on_request_test + $documents:documents_test"
b query --output=build "$documents:edit_time_rig_test" | tee /work/out/split/edit_time_rig_test.build
b query --output=build "$documents:on_request_test" >/work/out/split/on_request_test.build
b query --output=build "$documents:documents_test" >/work/out/split/documents_test.build
grep -q 'TestTheRigFindsTheSpanOfAnEdit' /work/out/split/edit_time_rig_test.build
grep -q 'TestEditTimeHold' /work/out/split/on_request_test.build
grep -q 'TestEditTimeHold' /work/out/split/documents_test.build
if grep -q 'TestTheRigFindsTheSpanOfAnEdit' /work/out/split/documents_test.build; then
	echo 'documents_test names the rig test' >&2
	exit 1
fi
b shutdown
printf 'BAZEL loads the parts of the documents package\n'
