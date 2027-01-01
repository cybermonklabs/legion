#!/usr/bin/env bash
# people-sharednow-flake.sh BASELINE TIMES: natscallout_postgres_test TIMES times on this state and on BASELINE, three at a time, with what each failure says
main() {
  set -uo pipefail
  . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
  B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
  for state in HEAD "$1"; do
    git checkout -q --detach "$state" || exit 3
    "${B[@]}" test --jobs=8 --local_test_jobs=3 --runs_per_test="$2" --nocache_test_results --keep_going --spawn_strategy=local --test_output=errors --test_summary=terse //packages/envoy/internal/cipher/natscallout:natscallout_postgres_test >/tmp/bt.log 2>&1
    echo "FLAKE_STATE $(git rev-parse --short HEAD) exit $?"
    grep -aE '^//.*(FAILED|PASSED|TIMEOUT)|^ *--- FAIL|^Executed|^ERROR' /tmp/bt.log | cut -c1-300 | tail -40
    grep -aE -B14 -A14 '_test\.go:[0-9]+: *$' /tmp/bt.log | cut -c1-400 | head -150
  done
  "${B[@]}" shutdown; echo "FLAKE_EXIT 0"; exit 0
}
main "$@"
