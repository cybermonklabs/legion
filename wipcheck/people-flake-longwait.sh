#!/usr/bin/env bash
# people-flake-longwait.sh RUNS: cipherd_long_wait_test RUNS times on this state and on main (the last commit before the repair's), beside three shards, with what each failed test said
set -uo pipefail
runs=$1
. .github/scripts/ci-tools.sh
tools=$(mktemp -d)
command -v bazel >/dev/null || { ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
P=//packages/envoy/cmd/cipherd
T=("$P:cipherd_long_wait_test" "$P:cipherd_test_shard_5" "$P:cipherd_test_shard_11" "$P:cipherd_login_silence_test")
measure() {
  "${B[@]}" build --config=ci --jobs=8 --local_resources=cpu=8 --spawn_strategy=local "${T[@]}" >/tmp/build.log 2>&1; printf 'LONG_%s_BUILD_EXIT %d\n' "$1" "$?"
  "${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --local_test_jobs=3 --flaky_test_attempts=1 --runs_per_test=4 --runs_per_test="$P:cipherd_long_wait_test@$runs" --cache_test_results=no --spawn_strategy=local --test_output=errors --test_summary=detailed "${T[@]}" >"/tmp/bt.$1.log" 2>&1; printf 'LONG_%s_TEST_EXIT %d\n' "$1" "$?"
  grep -aE '^//|Stats over|^ERROR' "/tmp/bt.$1.log" | cut -c1-200 | sed "s/^/LONG_$1 /"
  grep -aoE -- '--- FAIL: Test[^ ]+ ' "/tmp/bt.$1.log" | sort | uniq -c | sed "s/^/LONG_$1 /"
  printf 'LONG_%s_SAID\n' "$1"
  python3 -I - "/tmp/bt.$1.log" <<'PY'
import re, sys
said = open(sys.argv[1], errors="replace").read()
for m in re.finditer("\x0f(.*?)\x0e", said, re.S):
    text = re.sub(r"eyJ[\w.-]+", "TOKEN", m.group(1))
    print("SAID", " ".join(text.split())[:900])
for line in said.splitlines():
    if "could not tell these paths" in line or "could not be told its session" in line:
        print("BROKER", line.strip()[:500])
PY
}
measure MINE
git checkout "$2" -- packages docs bazel || { echo LONG_NO_MAIN; exit 1; }
git diff --cached --stat | tail -n 9
measure MAIN
"${B[@]}" shutdown
