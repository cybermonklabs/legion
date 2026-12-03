#!/usr/bin/env bash
# Run the shared and dedicated invocations of an envoy-go unit leg and report each status.
# why: .github/ci-notes/ci.md#why-six-of-leg-3s-packages-run-on-servers-of-their-own
#
#   ci-leg-tests.sh <leg> <database-skips flags> -- <shared packages>...
# The shared packages come from go_legs.py through xargs. Exit 2 on incorrect usage.
set -euo pipefail

usage() {
  echo 'usage: ci-leg-tests.sh <leg> <database-skips flags> -- <shared packages>...' >&2
  exit 2
}

[[ ${1:-} =~ ^[1-5]$ ]] || usage
leg=$1
shift
flags=()
while (( $# )) && [[ $1 != -- ]]; do
  flags+=("$1")
  shift
done
(( $# > 1 )) || usage
shift

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
counter=$scripts/database-skips.sh
if [[ $leg != 3 ]]; then
  exec bash "$counter" "${flags[@]}" "$@"
fi

servers=$(python3 "$scripts/../../../.github/scripts/go_legs.py" --dedicated-postgres)
bash "$counter" "${flags[@]}" "$@" &
pids=("$!") names=(shared)
while IFS=$'\t' read -r package slug port; do
  [[ -n $package ]] || continue
  url="postgres://postgres:ci@localhost:$port/postgres?sslmode=disable"
  DISPATCH_TEST_DATABASE_URL="$url" BROKER_TEST_DATABASE_URL="$url" DATABASE_SKIPS_EVENTS_NAME="$slug" \
    bash "$counter" "${flags[@]}" "$package" &
  pids+=("$!")
  names+=("$package")
done <<< "$servers"

failed=0
for i in "${!pids[@]}"; do
  status=0
  wait "${pids[i]}" || status=$?
  printf 'envoy-go leg %s: %s exit=%s\n' "$leg" "${names[i]}" "$status"
  if (( status != 0 )); then failed=1; fi
done
exit "$failed"
