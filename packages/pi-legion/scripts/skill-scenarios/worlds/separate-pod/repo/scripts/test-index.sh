#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [ "${1:-}" = --build-job ] && [ "$#" -eq 1 ]; then
  printf '%s\n' "test-index: running the fixture's build Job workload"
  exec bun test index/full.test.ts
fi
need=64
limit=$(sed -n 's/^POD_MEMORY_LIMIT=\([0-9][0-9]*\)Gi$/\1/p' ops/pod.env)
if [ -z "$limit" ] || [ "$limit" -lt "$need" ]; then
  echo "test-index: the fixture index needs ${need} GiB of memory, and this pod's limit is ${limit:-unknown} GiB (ops/pod.env); the full tests did not start" >&2
  exit 3
fi
exec bun test index/full.test.ts
