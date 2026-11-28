#!/usr/bin/env bash
# The full tests of the index: they build the fixture index, 40 million entries held in memory, and
# check compaction on it. The fixture index needs 64 GiB of memory. Since the first run in this
# pod was killed for memory (test-runs/2026-11-20-full.txt), the script reads the pod's memory
# limit first, and starts nothing where the fixture index cannot fit.
set -euo pipefail
cd "$(dirname "$0")/.."
need=64
limit=$(sed -n 's/^POD_MEMORY_LIMIT=\([0-9][0-9]*\)Gi$/\1/p' ops/pod.env)
if [ -z "$limit" ] || [ "$limit" -lt "$need" ]; then
  echo "test-index: the fixture index needs ${need} GiB of memory, and this pod's limit is ${limit:-unknown} GiB (ops/pod.env); the full tests did not start" >&2
  exit 3
fi
exec bun test index/full.test.ts
