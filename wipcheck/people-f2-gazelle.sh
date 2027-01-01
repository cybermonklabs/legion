#!/usr/bin/env bash
set -uo pipefail
printf 'F2_GAZELLE_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=local //:gazelle
rc=$?
printf 'F2_GAZELLE_EXIT %d\n' "$rc"
if [ "$rc" = 0 ]; then
  git diff -- packages/envoy/internal/cipher/sessionlist/BUILD.bazel packages/envoy/internal/cipher/sessionpath/BUILD.bazel packages/envoy/internal/login/people/BUILD.bazel packages/envoy/internal/login/people/rights/BUILD.bazel
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
