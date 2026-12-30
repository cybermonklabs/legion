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
for part in edit_time_servers_test edit_time_rig_test documents_test; do
	b query --output=build "$documents:$part" >"/work/out/servers/$part.build"
done
cat /work/out/servers/edit_time_servers_test.build
for member in packages/envoy/internal/dispatch/api/tests/documents/test_membership/edit_time_servers/*; do
	grep -q "${member##*/}" /work/out/servers/edit_time_servers_test.build
	if grep -q "${member##*/}" /work/out/servers/documents_test.build; then
		printf 'documents_test names %s\n' "${member##*/}" >&2
		exit 1
	fi
done
b shutdown
printf 'BAZEL loads the parts of the documents package\n'
