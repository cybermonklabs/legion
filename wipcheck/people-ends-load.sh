#!/usr/bin/env bash
# people-ends-load.sh ROWS CONTROL...: the tenfold load with ROWS ended pods and accounts stored, once for each control ("none" is the load itself, which has to pass; each other one has to fail tenfold.*.scalar.completed)
set -uo pipefail
export GOMAXPROCS=8 REVOCATION_CHECK_ENDED_ROWS=$1; shift
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; work=$(mktemp -d); H=$(git rev-parse HEAD); printf 'LOAD_HEAD %s\n' "$H"
go -C packages/envoy build -tags testhooks -buildvcs=true -o "$work/cipherd" ./cmd/cipherd || exit 1
for control in "$@"; do
  c=$control; [ "$c" != none ] || c=
  REVOCATION_CHECK_CONTROL="$c" CIPHER_BINARY="$work/cipherd" CIPHER_COMMIT=$H REVOCATION_CHECK_SUMMARY="$work/$control.jsonl" bash packages/envoy/scripts/revocation-check.sh tenfold
  rc=$?; printf 'LOAD_EXIT %s %d\n' "$control" "$rc"
  [ ! -f "$work/$control.jsonl" ] || jq -r --arg c "$control" '"LOAD_ROW \($c) \(.row) \(.pass) \(.observed // .got // "" | tostring | .[0:400])"' "$work/$control.jsonl"
  [ ! -f "$work/$control.jsonl" ] || { printf 'LOAD_SUMMARY_BEGIN %s\n' "$control"; gzip -9c "$work/$control.jsonl" | base64 -w 180; echo LOAD_SUMMARY_END; }
  if [ "$control" = none ]; then [ "$rc" = 0 ] || bad=1
  else jq -e -s 'any(.[]; (.row | test("^tenfold\\..*\\.scalar\\.completed$")) and .pass == false)' "$work/$control.jsonl" >/dev/null && [ "$rc" = 1 ] || bad=1; fi
done
printf 'LOADS_AS_EXPECTED %d\n' "$bad"; exit "$bad"
