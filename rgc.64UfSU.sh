#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-controls: the change does not apply"; exit 3; }
for c in predecessor-time-truncates predecessor-expired-waits predecessor-publish-time marker-past-stored-bound marker-with-body keep-old-identity successor-replaces-copy-nonce predecessor-keeps-restored-tip; do
  p=packages/envoy/internal/fanout/controls/$c.patch
  git apply "$p" || { echo "remote-controls $c: DOES NOT APPLY"; continue; }
  while IFS= read -r cmd; do
    echo "remote-controls $c RUN: $cmd"
    bash -c "$cmd" >/tmp/ctl.log 2>&1
    grep -E '^(--- FAIL|    --- FAIL|FAIL|ok|panic: test timed out)|_test.go:[0-9]+:' /tmp/ctl.log | head -30
    if grep -q 'panic: test timed out' /tmp/ctl.log; then
      echo "remote-controls $c: TIMED OUT"
    elif grep -q -E '^--- FAIL' /tmp/ctl.log; then
      echo "remote-controls $c: FAILS AS REQUIRED"
    else
      echo "remote-controls $c: DID NOT FAIL"
      tail -20 /tmp/ctl.log
    fi
  done < <(grep -E '^  go -C packages/envoy test' "$p" | sed -e 's/^  //')
  git apply -R "$p" || { echo "remote-controls $c: DOES NOT REVERT"; exit 4; }
done
exit 0
