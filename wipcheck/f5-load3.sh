#!/usr/bin/env bash
# f5-load3.sh CONTROL...: the tenfold load at one check of each token every six seconds, once for each control ("none" is the load itself)
set -uo pipefail
export GOMAXPROCS=8; bad=0; work=$(mktemp -d); H=$(git rev-parse HEAD); printf 'LOAD_HEAD %s\n' "$H"
go -C packages/envoy build -tags testhooks -buildvcs=true -o "$work/cipherd" ./cmd/cipherd || exit 1
for control in "$@"; do
  c=$control; [ "$c" != none ] || c=
  REVOCATION_CHECK_CONTROL="$c" REVOCATION_CHECK_SCALAR_SECONDS=6 CIPHER_BINARY="$work/cipherd" CIPHER_COMMIT=$H REVOCATION_CHECK_SUMMARY="$work/$control.jsonl" bash packages/envoy/scripts/revocation-check.sh tenfold
  rc=$?; printf 'LOAD_EXIT %s %d\n' "$control" "$rc"
  [ ! -f "$work/$control.jsonl" ] || { printf 'LOAD_SUMMARY_BEGIN %s\n' "$control"; cat "$work/$control.jsonl"; echo LOAD_SUMMARY_END; jq -r --arg c "$control" '"LOAD_ROW \($c) \(.row) \(.pass)"' "$work/$control.jsonl"; }
  if [ "$control" = none ]; then [ "$rc" = 0 ] || bad=1; else [ "$rc" != 0 ] || bad=1; fi
done
printf 'LOADS_AS_EXPECTED %d\n' "$bad"; exit "$bad"
