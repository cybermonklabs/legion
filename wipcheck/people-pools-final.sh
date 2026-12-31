#!/usr/bin/env bash
# people-pools-final.sh RUNS: Gazelle, every small and medium target of cmd/cipherd and logindb once in the form of ci, then cipherd_long_wait_test RUNS times beside three targets
set -uo pipefail
. .github/scripts/ci-tools.sh
tools=$(mktemp -d)
command -v bazel >/dev/null || { ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
O=(--config=ci --jobs=8 --local_resources=cpu=8 --spawn_strategy=local)
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; printf 'POOLS_GAZELLE_EXIT %d\n' "$?"
git diff --stat; git diff --quiet; printf 'POOLS_BUILD_FILES_CURRENT %d\n' "$?"
P=//packages/envoy/cmd/cipherd
A=("$P:all" //packages/envoy/internal/cipher/logindb:all)
"${B[@]}" build "${O[@]}" --build_tests_only --test_size_filters=small,medium "${A[@]}" >/tmp/build.log 2>&1; printf 'POOLS_BUILD_EXIT %d\n' "$?"
"${B[@]}" test "${O[@]}" --build_tests_only --test_size_filters=small,medium --local_test_jobs=3 --flaky_test_attempts=1 --cache_test_results=no --test_output=errors --test_summary=short "${A[@]}" >/tmp/bt.log 2>&1; printf 'POOLS_TEST_EXIT %d\n' "$?"
grep -aE '^//|^Executed|^ERROR' /tmp/bt.log | cut -c1-160
L=("$P:cipherd_long_wait_test" "$P:cipherd_test_shard_5" "$P:cipherd_test_shard_11" "$P:cipherd_login_silence_test")
"${B[@]}" test "${O[@]}" --local_test_jobs=3 --flaky_test_attempts=1 --runs_per_test=8 --runs_per_test="$P:cipherd_long_wait_test@$1" --cache_test_results=no --test_output=errors --test_summary=detailed "${L[@]}" >/tmp/long.log 2>&1; printf 'POOLS_LONG_EXIT %d\n' "$?"
grep -aE '^//|Stats over|^ERROR' /tmp/long.log | cut -c1-160
python3 -I - /tmp/bt.log /tmp/long.log <<'PY'
import re, sys
for name in sys.argv[1:]:
    said = open(name, errors="replace").read()
    for m in re.findall(r"--- FAIL: \S+ \(\S+\)", said): print("POOLS_FAIL", name, m)
    for m in re.findall("\x0f(.*?)\x0e", said, re.S): print("POOLS_SAID", " ".join(re.sub(r"eyJ[\w.-]+", "TOKEN", m).split())[:400])
PY
"${B[@]}" shutdown
