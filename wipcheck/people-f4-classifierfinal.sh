#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
bash wipcheck/why.sh nats-people-unknown-is-limited
rc=$?
printf 'F4_MEMBER_CONTEXT_CONTROL_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=local //:gazelle
rc=$?
printf 'F4_CLASSIFIER_GAZELLE_EXIT %d\n' "$rc"
if [[ "$rc" = 0 ]]; then
  git diff -- packages/envoy/internal/cipher/projectaccess/BUILD.bazel
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
