#!/usr/bin/env bash
set -euo pipefail
status=0
timeout 30 sudo -n systemd-run --scope --quiet -p MemoryMax=32M -p MemorySwapMax=0 -- \
  /usr/bin/python3 -c 'x = bytearray(96 * 1024 * 1024); x[::4096] = b"x" * (len(x) // 4096)' || status=$?
if [[ $status != 137 ]]; then
  printf 'Expected SIGKILL in the 32 MiB scope; got exit %s\n' "$status" >&2
  exit 2
fi
echo 'Bounded allocation ended with SIGKILL'
exit 1
