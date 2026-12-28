#!/usr/bin/env bash
set -euo pipefail
repo=$PWD out=$RUNNER_TEMP/silent disk=$HOME/silent-disk
mkdir -p "$out" "$disk"
bazel build --config=ci //bazel/clickhouse:clickhouse //bazel/clickhouse:state_migrated //packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate > "$out/build.log" 2>&1 || { tail -40 "$out/build.log"; exit 2; }
p=$(bazel cquery --config=ci --output=files //bazel/clickhouse:clickhouse 2>/dev/null | tail -1)
root=$(bazel info --config=ci execution_root 2>/dev/null)
ch=$(readlink -f "$root/$p"); [ -x "$ch" ] || ch=$(readlink -f "$(bazel info --config=ci output_base 2>/dev/null)/$p")
[ -x "$ch" ] || { echo "no ClickHouse at $p"; exit 2; }
place() { readlink -f "$root/$(bazel cquery --config=ci --output=files "$1" 2>/dev/null | tail -1)"; }
state=$(place //bazel/clickhouse:state_migrated) tool=$(place //packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate)
[ -d "$state" ] && [ -x "$tool" ] || { echo "no state at $state or tool at $tool"; exit 2; }
bazel shutdown
echo "SILENT machine: $(grep -m1 '^model name' /proc/cpuinfo | sed 's/^[^:]*: *//'), $(nproc) CPUs, $(free -m | awk '/^Mem/{print $2}') MiB; program $ch on $(df --output=source,fstype "$ch" | tail -1); the load on $(df --output=source,avail -BG "$disk" | tail -1)"
for i in 1 2 3 4; do head -c 2G /dev/urandom > "$disk/big.$i"; done
fx=$repo/packages/envoy/internal/dispatch/telemetry/telemetrytest/clickhouse
export RUNFILES_DIR=/ CLICKHOUSE=${ch#/} CLICKHOUSE_CONFIG=${repo#/}/bazel/clickhouse/config.xml CLICKHOUSE_BASE_USERS=${repo#/}/bazel/clickhouse/users.xml \
  CLICKHOUSE_FIXTURE_CONFIG=${fx#/}/legion.xml CLICKHOUSE_FIXTURE_USERS=${fx#/}/users.xml CLICKHOUSE_FIXTURE_REPLICA= CLICKHOUSE_STATE=${state#/} CLICKHOUSE_STATE_TOOL=${tool#/} CLICKHOUSE_MEMORY=858993459 LEGION_REPLICA= \
  MALLOC_CONF=dirty_decay_ms:0,percpu_arena:disabled,narenas:2 TZ=UTC
python3 "$RUNNER_TEMP/tools/silent.py" "$repo" "$out" "$ch" "$disk" 2>&1 | tee "$out/silent.txt"
