#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
while pgrep -f "bash /legion/scratch/tmp/rs-(compile|next|tests).sh" > /dev/null; do sleep 10; done
WS=/legion/scratch/tmp/ws-rs
D=$WS/packages/envoy/internal/fanout/controls
cd "$WS" || exit 2
for name in "$@"; do
  p=$D/$name.patch
  if ! git apply "$p"; then
    echo "### $name APPLY FAILED"
    continue
  fi
  grep -E '^  go -C ' "$p" | while IFS= read -r cmd; do
    echo "### $name: $cmd"
    flock -o -w 3600 "$LOCK" bash -c "$cmd" < /dev/null 2>&1 | grep -E '^\s*--- FAIL|^FAIL|^ok |panic: test timed out|^PASS$|_test\.go:[0-9]+:' | head -12
  done
  git apply -R "$p" || echo "### $name REVERT FAILED"
done
echo "### done"
