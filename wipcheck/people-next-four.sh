#!/usr/bin/env bash
# people-next-four.sh LABEL...: each named Bazel test by itself, three times, with the whole log of a run that fails
set -uo pipefail
. .github/scripts/ci-tools.sh; t=$(mktemp -d); ci_tools_fetch bazel "$t/bazel" || exit "$?"; chmod +x "$t/bazel"; export PATH="$t:$PATH"
nproc; cat /proc/loadavg; grep -m1 'model name' /proc/cpuinfo
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m); bad=0
"${B[@]}" build --jobs=8 --spawn_strategy=local "$@" >/tmp/b.log 2>&1; echo "FOUR_BUILD_EXIT $?"
for l in "$@"; do
  "${B[@]}" test --local_test_jobs=1 --runs_per_test=3 --runs_per_test_detects_flakes=false --nocache_test_results --spawn_strategy=local --test_output=errors --test_summary=detailed "$l" >/tmp/t.log 2>&1; rc=$?; cat /proc/loadavg
  grep -aE '(PASSED|FAILED|TIMEOUT|Stats over)' /tmp/t.log | cut -c1-200 | sort -u | head -8; echo "FOUR_TEST_EXIT $rc $l"
  [ "$rc" = 0 ] || { bad=1; grep -avE '^ +[a-z_]+_test\.go:[0-9]+: > ' /tmp/t.log | cut -c1-400 | tail -160; }
done
"${B[@]}" shutdown; echo "FOUR_EXIT $bad"; exit "$bad"
