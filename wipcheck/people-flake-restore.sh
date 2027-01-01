#!/usr/bin/env bash
# people-flake-restore.sh RUNS MAIN: cipherd_long_wait_test RUNS times on main and on this state, main first; the failed tests, their words and how often each
set -uo pipefail
runs=$1
. .github/scripts/ci-tools.sh
tools=$(mktemp -d)
command -v bazel >/dev/null || { ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
T=//packages/envoy/cmd/cipherd:cipherd_long_wait_test
mine=$(git rev-parse HEAD)
measure() {
  "${B[@]}" build --config=ci --jobs=8 --local_resources=cpu=8 --spawn_strategy=local "$T" >/tmp/build.log 2>&1; printf 'RESTORE_%s_BUILD_EXIT %d\n' "$1" "$?"
  "${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --local_test_jobs=4 --flaky_test_attempts=1 --runs_per_test="$runs" --cache_test_results=no --spawn_strategy=local --test_output=errors --test_summary=detailed "$T" >"/tmp/bt.$1.log" 2>&1; printf 'RESTORE_%s_TEST_EXIT %d\n' "$1" "$?"
  grep -aE '^//|Stats over|^ERROR' "/tmp/bt.$1.log" | cut -c1-200 | sed "s/^/RESTORE_$1 /"
  grep -aoE -- '--- FAIL: Test[^ ]+ ' "/tmp/bt.$1.log" | sort | uniq -c | sed "s/^/RESTORE_$1 /"
  python3 -I - "/tmp/bt.$1.log" "$1" <<'PY'
import collections, re, sys
said = open(sys.argv[1], errors="replace").read()
words = collections.Counter(" ".join(re.sub(r"eyJ[\w.-]+", "TOKEN", m).split())[:400] for m in re.findall("\x0f(.*?)\x0e", said, re.S))
for text, times in words.most_common():
    print("RESTORE_" + sys.argv[2], "SAID", times, text)
PY
}
git checkout "$2" -- packages docs bazel || { echo RESTORE_NO_MAIN; exit 1; }
measure MAIN
git checkout "$mine" -- packages docs bazel || exit 1
measure MINE
"${B[@]}" shutdown
