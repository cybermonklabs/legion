#!/usr/bin/env bash
set -uo pipefail
printf 'F1_GAZELLE_HEAD %s\n' "$(git rev-parse HEAD)"
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle
rc=$?
printf 'F1_GAZELLE_EXIT %d\n' "$rc"
if [ "$rc" = 0 ]; then
  git diff -- packages/envoy/accesswire/BUILD.bazel packages/envoy/internal/login/people/BUILD.bazel packages/envoy/internal/login/people/rights/BUILD.bazel
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
