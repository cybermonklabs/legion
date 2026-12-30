#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
bash wipcheck/people-f2-gazelle.sh
rc=$?
[ "$rc" = 0 ] || exit "$rc"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --config=ci --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=local //:gazelle_test //packages/envoy/internal/cipher/sessionlist:sessionlist_test //packages/envoy/cmd/architecture-check:architecture_notes
rc=$?
printf 'F2_STEP1_BAZEL_EXIT %d\n' "$rc"
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
