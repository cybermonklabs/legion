#!/usr/bin/env bash
# Scratch, never merged: event_store_boot_test with a refresh held, in main's order and in the new one, and
# the new test as it is, three times.
set -euo pipefail
source .github/scripts/ci-tools.sh
bin=$RUNNER_TEMP/bin
mkdir -p "$bin"
ci_tools_fetch bazel "$bin/bazel.real"
chmod +x "$bin/bazel.real"
printf '#!/bin/sh\nexec "%s" --host_jvm_args=-Xmx14g "$@"\n' "$bin/bazel.real" > "$bin/bazel"
chmod +x "$bin/bazel"
export PATH=$bin:$PATH
# As .github/actions/setup-bazel/home-rc.sh does for a runner: .bazelrc defines ci for build and test alone.
echo 'common:ci --color=no' >> "$HOME/.bazelrc"
out=/work/out/boot
mkdir -p "$out"
file=packages/envoy/cmd/dispatch/event_store_boot_test.go
target=//packages/envoy/cmd/dispatch:event_store_boot_test
cp "$file" "$RUNNER_TEMP/new.go"
echo "BOOT at $(git rev-parse HEAD)"
run() { # <name> <test file> <option>...
  local name=$1 code=0; cp "$2" "$file"; shift 2
  bazel test --config=ci --nocache_test_results --test_output=all --local_test_jobs=1 --test_timeout=60,300,900,4200 "$@" "$target" > "$out/$name.log" 2>&1 || code=$?
  echo "BOOT == $name: bazel test exit $code"
  grep -E 'HOLD|step 4: (before|after)|_test\.go:[0-9]+: step [0-9]: (legion_reader reads|before the snapshot)|^ *--- (PASS|FAIL)|^PASS|^FAIL|^Executed|ERROR|TIMEOUT|\.go:[0-9]+:[0-9]+:' "$out/$name.log" | cut -c1-420 | head -30 | sed 's/^/BOOT    /' || true
}
git show HEAD~1~1:"$file" > "$RUNNER_TEMP/main.go"
run nowait-running scripts/boot-nowait-running.go.txt
run new-running scripts/boot-new-running.go.txt
for i in 1 2 3; do
  run "main-$i" "$RUNNER_TEMP/main.go"
  run "new-$i" "$RUNNER_TEMP/new.go"
done
grep -hE -- '--- (PASS|FAIL): TestDispatchApplies' "$out"/main-*.log "$out"/new-*.log | sed 's/^/BOOT TIME /' || true
