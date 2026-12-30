#!/usr/bin/env bash
# people-flake-ci.sh RUNS [LABEL...]: the test of the session lists in the form of ci, on four processors with its neighbours beside it, RUNS times
set -uo pipefail
runs=$1; shift
printf 'FLAKE_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
allowed=$(taskset -cp $$ | sed 's/.*: //')
four=$(python3 -I -c '
import sys
cpus = []
for part in sys.argv[1].split(","):
    first, _, last = part.partition("-")
    cpus += range(int(first), int(last or first) + 1)
print(",".join(map(str, cpus[:4])))' "$allowed")
printf 'FLAKE_CPUS allowed %s used %s\n' "$allowed" "$four"
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
P=//packages/envoy/cmd/cipherd
[ $# -gt 0 ] || set -- "$P:cipherd_test_shard_5" "$P:cipherd_test_shard_6" "$P:cipherd_test_shard_7" "$P:cipherd_paths_outage_test" "$P:cipherd_login_silence_test"
"${B[@]}" build --config=ci --build_tests_only --test_size_filters=small --jobs=8 --local_resources=cpu=8 --spawn_strategy=local "$@" >/tmp/build.log 2>&1
printf 'FLAKE_BUILD_EXIT %d\n' "$?"
"${B[@]}" shutdown
began=$SECONDS
taskset -c "$four" "${B[@]}" test --config=ci --build_tests_only --test_size_filters=small --jobs=8 --local_resources=cpu=4 --flaky_test_attempts=1 --runs_per_test="$runs" --cache_test_results=no \
  --spawn_strategy=local --test_output=errors --test_summary=detailed "$@" >/tmp/bt.log 2>&1
printf 'FLAKE_TEST_EXIT %d after %d s\n' "$?" "$((SECONDS - began))"
grep -E '^//|Stats over|^ERROR' /tmp/bt.log | cut -c1-300
logs=$(taskset -c "$four" "${B[@]}" info --config=ci bazel-testlogs 2>/dev/null)
count() { find -L "$logs" -path '*cmd/cipherd*' -name test.log -exec grep -hE -- "$1" {} + | wc -l; }
printf 'FLAKE_CASE passed %d failed %d\n' "$(count '^ *--- PASS: TestASessionsListOutlivesItsLoginsAndItsMoves/a_move_there_and_back')" "$(count '^ *--- FAIL: TestASessionsListOutlivesItsLoginsAndItsMoves/a_move_there_and_back')"
printf 'FLAKE_ALL_FAILS\n'
find -L "$logs" -path '*cmd/cipherd*' -name test.log -exec grep -HE -- '^ *--- FAIL|^panic' {} + | sed "s#^$logs/##" | cut -c1-260 | sort | uniq -c
printf 'FLAKE_ERRORS\n'
find -L "$logs" -path '*cmd/cipherd*' -name test.log -exec grep -lE -- '^ *--- FAIL' {} + | while read -r log; do
  printf 'FLAKE_LOG %s\n' "${log#"$logs"/}"
  grep -E "could not be told|could not read|_test\.go:[0-9]+: |said of the paths" "$log" | grep -vE ': > (POST|GET|PUT|CONNECT|DELETE) ' | cut -c1-900 | tail -n 40
done
"${B[@]}" shutdown
