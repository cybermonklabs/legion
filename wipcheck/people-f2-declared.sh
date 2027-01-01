#!/usr/bin/env bash
set -uo pipefail
printf 'F2_DECLARED_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
startup=(--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
limits=(--jobs=2 --local_resources=cpu=2 --local_resources=memory=2048)
trap 'bazel "${startup[@]}" shutdown' EXIT
bazel "${startup[@]}" run "${limits[@]}" --spawn_strategy=local //:gazelle
rc=$?
printf 'F2_DECLARED_GAZELLE_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
git diff -- packages/envoy/internal/cipher/sessionlist/BUILD.bazel packages/envoy/internal/cipher/sessionpath/BUILD.bazel packages/envoy/internal/login/people/BUILD.bazel packages/envoy/internal/login/people/rights/BUILD.bazel
bazel "${startup[@]}" test --config=ci "${limits[@]}" --local_test_jobs=1 //:gazelle_test //packages/envoy/cmd/architecture-check:architecture_notes //packages/envoy/internal/login/people:people_test //packages/envoy/internal/login/people/rights:rights_test //packages/envoy/internal/cipher/sessionpath:sessionpath_test //packages/envoy/internal/cipher/sessionlist:sessionlist_test //packages/envoy/internal/cipher/logindb:logindb_test //packages/envoy/internal/cipher/ends:ends_test
rc=$?
printf 'F2_DECLARED_TEST_EXIT %d\n' "$rc"
exit "$rc"
