#!/usr/bin/env bash
# Scratch (INFRA-8856 c-key): one uncached `bazel test` of one target with a fresh Bazel server
# under strace, so the trace holds the test spawn from the server's exec of linux-sandbox on: the
# sandbox's set-up, test-setup.sh, the target's `before` step and program, and the test.xml spawn.
# A shutdown first makes the traced client start the server, so every process the server spawns is
# a tracee; --max_idle_secs ends the server, and strace with it, soon after the command.
#
#   traced.sh <target in //packages/dispatch> <out dir>
set -uo pipefail

target=$1
out=$2
mkdir -p "$out"
: "${LEGION_PREPUSH_STRACE:?install-strace exports LEGION_PREPUSH_STRACE}"
# ci-leg.sh names this file for a leg's tests; it is the one file outside the sandbox the check lets
# a target read.
export LEGION_BROWSER_IDENTITY_FILE="$RUNNER_TEMP/run-identity.env"
"$LEGION_PREPUSH_STRACE" -V | head -1 > "$out/strace-version.txt"

bazel shutdown
"$LEGION_PREPUSH_STRACE" -f --seccomp-bpf -ttt -y --decode-pids=comm,pidns -s 4096 \
  -e trace=%file,%process,unshare,setns,fchdir \
  -o "$out/trace.txt" -- \
  bazel --max_idle_secs=15 test --config=ci --nocache_test_results --test_output=errors \
  --build_event_json_file="$out/bep.json" "//packages/dispatch:$target"
echo "$?" > "$out/status"
echo "traced.sh: $target exited $(cat "$out/status"); the trace has $(wc -l < "$out/trace.txt") lines"

testlogs=$(bazel info --config=ci bazel-testlogs)
bin=$(bazel info --config=ci bazel-bin)
cp "$testlogs/packages/dispatch/$target/test.log" "$out/test.log" || true
cp "$bin/packages/dispatch/$target.runfiles/MANIFEST" "$out/runfiles-MANIFEST"
