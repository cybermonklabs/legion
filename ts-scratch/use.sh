#!/usr/bin/env bash
# Runs the reviewer's own probe on the fixed files, then the host program with wrong input.
cd "$(git rev-parse --show-toplevel)" || exit 1
probe=packages/envoy-client/src/__tests__/keeper-switch-probe.test.ts
[ -e "$probe" ] && exit 1
bad=$(mktemp /tmp/ts-badconfig.XXXXXX)
trap 'rm -f "$probe" "$bad"' EXIT
awk 'on { print } /^===== keeper-switch-probe.test.ts$/ { on = 1 }' ts-scratch/probes6.txt > "$probe"
echo "=== the reviewer's probe"
(cd packages/envoy-client && bun test --timeout 45000 src/__tests__/keeper-switch-probe.test.ts) 2>&1
echo "rc=$?"
echo "=== the host with no config"
bun scripts/e2e/session-path-host.ts 2>&1
echo "rc=$?"
echo '{"broker":"http://127.0.0.1:1"}' > "$bad"
echo "=== the host with a config that lacks fields"
bun scripts/e2e/session-path-host.ts "$bad" 2>&1
echo "rc=$?"
