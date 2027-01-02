#!/usr/bin/env bash
# Scratch only (never on the PR branch): one Job runs the unpatched control, then each planted fault.
set -uo pipefail
dir=scratch/inctcp
bindir=$RUNNER_TEMP/bin
mkdir -p "$bindir"
# shellcheck disable=SC1091
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel"
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
actors=//packages/daemon/internal/runtime/actors:actors_test
substrate=//packages/daemon/internal/runtime/actors/substrate:substrate_test
atefake=//packages/atefake:atefake_test

run() {
  local name=$1 patch=$2 rc
  shift 2
  if [ -n "$patch" ] && ! git apply "$dir/$patch"; then
    echo "RESULT $name patch-did-not-apply"
    return
  fi
  git diff --stat | sed "s/^/  $name diff| /"
  bazel test --config=ci --nocache_test_results --test_output=errors "$@" > "$RUNNER_TEMP/$name.log" 2>&1
  rc=$?
  echo "RESULT $name bazel_exit=$rc" | tee -a "$RUNNER_TEMP/results"
  awk '/^--- FAIL|^    --- FAIL|_test\.go:[0-9]+: |^FAIL|PASSED in|FAILED in|NO STATUS|ERROR: /' "$RUNNER_TEMP/$name.log" | awk 'NR <= 60' | sed "s/^/  $name| /"
  git checkout -q -- .
}

run control '' "$actors" "$substrate" "$atefake"
if ! grep -q 'RESULT control bazel_exit=0' "$RUNNER_TEMP/results"; then
  echo "control failed; no fault runs"
  exit 1
fi
run f1-no-binding-write fault-f1.diff "$actors"
run f2-no-binding-delete fault-f2.diff "$actors"
run f3-no-job-check fault-f3.diff "$actors"
run f4-no-preview-header fault-f4.diff "$actors" "$substrate"
run f5-doc-no-token-line fault-f5.diff "$actors"
run f6-externalname-gets-rule fault-f6.diff "$actors"
run f7-atefake-gate-off fault-f7.diff "$atefake"
run f8-no-port-chunks fault-f8.diff "$actors"
run f9-bind-replaces-inexact fault-f9.diff "$actors"
run f10-unbind-ignores-ownership fault-f10.diff "$actors"
run f11-sweep-keeps-deleting fault-f11.diff "$actors"
run f12-sweep-no-restore fault-f12.diff "$actors"
run f13-no-job-replace-touch fault-f13.diff "$actors"
run f14-serial-refresh fault-f14.diff "$actors"
run f15-unbounded-refresh fault-f15.diff "$actors"
run f16-no-job-name-check fault-f16.diff "$actors"
run f17-doc-no-reachable-label fault-f17.diff "$actors"
run f18-doc-no-cpu-request fault-f18.diff "$actors"
run f19-doc-no-job-name-selector fault-f19.diff "$actors"
run f20-no-service-domain-var fault-f20.diff "$actors"
run f21-name-check-only fault-f21.diff "$actors"
run f22-keeps-rules-after-failed-write fault-f22.diff "$actors"
run f23-owns-ignores-role fault-f23.diff "$actors"
run f24-resume-no-binding fault-f24.diff "$actors"
run f25-policy-lock-ignores-ctx fault-f25.diff "$actors"
run f26-doc-no-pod-exists-wait fault-f26.diff "$actors"
