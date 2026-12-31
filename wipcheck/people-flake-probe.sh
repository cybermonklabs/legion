#!/usr/bin/env bash
# people-flake-probe.sh RUNS: cipherd_long_wait_test RUNS times with the probe on this state, then RUNS times with the probe and the candidate; what the brokers of a failed test waited for
set -uo pipefail
runs=$1
. .github/scripts/ci-tools.sh
tools=$(mktemp -d)
command -v bazel >/dev/null || { ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
P=//packages/envoy/cmd/cipherd
T=("$P:cipherd_long_wait_test" "$P:cipherd_test_shard_5" "$P:cipherd_test_shard_11" "$P:cipherd_login_silence_test")
measure() {
  "${B[@]}" build --config=ci --jobs=8 --local_resources=cpu=8 --spawn_strategy=local "${T[@]}" >/tmp/build.log 2>&1; printf 'PROBE_%s_BUILD_EXIT %d\n' "$1" "$?"
  grep -aE 'error|\.go:[0-9]+' /tmp/build.log | cut -c1-240 | sed -n '1,12p'
  "${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --local_test_jobs=3 --flaky_test_attempts=1 --runs_per_test=8 --runs_per_test="$P:cipherd_long_wait_test@$runs" --cache_test_results=no --spawn_strategy=local --test_output=errors --test_summary=detailed "${T[@]}" >"/tmp/bt.$1.log" 2>&1; printf 'PROBE_%s_TEST_EXIT %d\n' "$1" "$?"
  grep -aE '^//|Stats over|^ERROR' "/tmp/bt.$1.log" | cut -c1-200 | sed "s/^/PROBE_$1 /"
  grep -aoE -- '--- FAIL: Test[^ ]+ ' "/tmp/bt.$1.log" | sort | uniq -c | sed "s/^/PROBE_$1 /"
  python3 -I - "/tmp/bt.$1.log" "$1" <<'PY'
import collections, re, sys
said, side = open(sys.argv[1], errors="replace").read(), sys.argv[2]
words = collections.Counter(" ".join(re.sub(r"eyJ[\w.-]+", "TOKEN", m).split())[:300] for m in re.findall("\x0f(.*?)\x0e", said, re.S))
for text, times in words.most_common():
    print("PROBE_" + side, "SAID", times, text)
shown = 0
for line in said.splitlines():
    if "BROKERLINE" in line and shown < 400:
        shown += 1
        print("PROBE_" + side, line.split("BROKERLINE", 1)[1].strip()[:420])
    elif "--- FAIL: Test" in line:
        print("PROBE_" + side, line.strip("\x16 ")[:160])
PY
}
git apply wipcheck/people-flake-probe-patch.sh || { echo PROBE_NO_PATCH; exit 1; }
measure NOW
git apply wipcheck/people-flake-warm-patch.sh || { echo PROBE_NO_WARM; exit 1; }
measure WARM
"${B[@]}" shutdown
