#!/usr/bin/env bash
# people-sharednow-why.sh BASELINE TIMES: natscallout_postgres_test TIMES times with the reason of each refusal, on this state, on this state without its tests at the hub's slow disk, and on BASELINE
main() {
  set -uo pipefail
  . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
  B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m); d=packages/envoy/internal/cipher/natscallout; mine=$(git rev-parse HEAD)
  for state in with without base; do
    case $state in base) git checkout -qf --detach "$1" ;; *) git checkout -qf --detach "$mine" ;; esac || exit 3
    sed -i 's/^\tvar refused \*Refusal$/\tif why := (*Refusal)(nil); errors.As(err, \&why) \&\& why != nil {\n\t\tprintln("REFUSED_WHY", why.Session, why.Reason, func() string { if why.Cause != nil { return why.Cause.Error() }; return "no cause" }())\n\t}\n&/' $d/callout.go
    [ $state = without ] && sed -i '/^func startOnASlowDisk/,/^}/s/^\tt.Helper()$/&\n\tt.Skip("left out")/' $d/shared_commit_test.go
    echo "WHY_STATE $state $(git rev-parse --short HEAD) $(git diff --stat | tail -1)"
    "${B[@]}" test --jobs=8 --local_test_jobs=3 --runs_per_test="$2" --nocache_test_results --keep_going --spawn_strategy=local --test_output=errors --test_summary=terse //$d:natscallout_postgres_test >/tmp/bt.log 2>&1
    grep -aE '^//.*(FAILED|PASSED|TIMEOUT)|^Executed|^ERROR|\.go:[0-9]+:[0-9]+: ' /tmp/bt.log | cut -c1-300 | tail -20
    grep -qaE '^ *--- FAIL' /tmp/bt.log || { f=$(find -L "$TMPDIR/bazel" -path '*testlogs*natscallout_postgres_test*' -name test.log 2>/dev/null | head -1); echo "WHY_LOG $f"; tail -25 "$f" | cut -c1-300; }
    grep -aE '^ *--- FAIL|_test\.go:[0-9]+: *$|REFUSED_WHY|no_clock_moved' /tmp/bt.log | cut -c1-420 | grep -a -B6 -A3 '_test\.go:' | head -80
  done
  "${B[@]}" shutdown; echo "WHY_EXIT 0"; exit 0
}
main "$@"
