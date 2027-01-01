#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
work=$(mktemp -d)
printf 'REPAIRED_LOAD_HEAD %s\n' "$(git rev-parse HEAD)"
if ! go -C packages/envoy build -tags testhooks -buildvcs=true -o "$work/cipherd" ./cmd/cipherd; then
  printf 'REPAIRED_LOAD_BUILD_EXIT 1\n'
  exit 1
fi
CIPHER_BINARY="$work/cipherd" CIPHER_COMMIT=$(git rev-parse HEAD) REVOCATION_CHECK_SUMMARY="$work/tenfold.jsonl" bash packages/envoy/scripts/revocation-check.sh tenfold
rc=$?
printf 'REPAIRED_LOAD_EXIT %d\n' "$rc"
if [ -f "$work/tenfold.jsonl" ]; then
  printf 'REPAIRED_LOAD_SUMMARY_BEGIN\n'
  cat "$work/tenfold.jsonl"
  printf 'REPAIRED_LOAD_SUMMARY_END\n'
fi
exit "$rc"
