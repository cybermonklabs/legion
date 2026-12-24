#!/usr/bin/env bash


set -euo pipefail

usage() {
  echo "usage: store-live-check.sh <store>; stores: gcp, onepassword" >&2
  exit 2
}

[ $# -eq 1 ] || usage
store="$1"

case "$store" in
  gcp)
    tag=gcplive
    packages=(./internal/cipher/secretstore/gcp/)
    timeout=10m
    variables=(BROKER_GCP_LIVE_PROJECT BROKER_GCP_LIVE_KMS_KEY)
    contracts=(TestGCPLiveRunsTheStoreContract TestGCPLiveRunsTheWriterContract)
    ;;
  onepassword)
    tag=onepasswordlive
    packages=(./internal/cipher/secretstore/onepassword/)
    timeout=30m
    variables=(BROKER_ONEPASSWORD_LIVE_VAULT OP_SERVICE_ACCOUNT_TOKEN OP_SERVICE_ACCOUNT_TOKEN_READONLY)
    contracts=(TestOnePasswordLiveRunsTheStoreContract TestOnePasswordLiveRunsTheWriterContract)
    ;;
  *)
    echo "store-live-check: no live tests for the store $store" >&2
    usage
    ;;
esac

missing=()
for name in "${variables[@]}"; do
  [ -n "${!name:-}" ] || missing+=("$name")
done
if [ ${#missing[@]} -gt 0 ]; then
  echo "store-live-check: the $store live tests need ${missing[*]}, which the environment does not set" >&2
  exit 1
fi

events="${STORE_LIVE_CHECK_EVENTS:-$(mktemp -t store-live-check-events.XXXXXX)}"

set +e
go test -json -count=1 -timeout "$timeout" -tags "$tag,testhooks" -run Live "${packages[@]}" >"$events" 2>&1
go_exit=$?
set -e

counts="$(
  awk -F'"' '
    /"Action":"pass"/ && /"Test":"/ { pass++ }
    /"Action":"skip"/ && /"Test":"/ { skip++ }
    /"Action":"fail"/ && /"Test":"/ { fail++ }
    END { printf "%d %d %d", pass, skip, fail }
  ' "$events"
)"
read -r passed skipped failed <<<"$counts"

tests_with() {
  grep -o "\"Action\":\"$1\",\"Package\":\"[^\"]*\",\"Test\":\"[^\"]*\"" "$events" |
    sed -E 's/.*"Test":"([^"]*)"/\1/' || true
}

if [ "$((passed + skipped + failed))" -eq 0 ]; then
  echo "UNKNOWN: go test wrote no events, so nothing ran and this run says nothing about the $store store (go test exited $go_exit)" >&2
  sed -n '1,40p' "$events" >&2
  exit 1
fi

echo "passed=$passed skipped=$skipped failed=$failed"
for action in skip:skipped fail:failed; do
  tests_with "${action%%:*}" | sed -E "s/^/${action##*:}: /" | sort -u
done

missing_contracts=()
for contract in "${contracts[@]}"; do
  contract_passed="$(tests_with pass | grep -cxF "$contract" || true)"
  store_passed="$(tests_with pass | grep -cxF "$contract/$store" || true)"
  cases_passed="$(tests_with pass | grep -cF "$contract/$store/" || true)"
  echo "live contract $contract: $cases_passed cases passed"
  if [ "$contract_passed" -eq 0 ] || [ "$store_passed" -eq 0 ] || [ "$cases_passed" -eq 0 ]; then
    missing_contracts+=("$contract")
  fi
done
echo "events: $events"

if [ "$passed" -eq 0 ] || [ "$skipped" -ne 0 ] || [ "$failed" -ne 0 ] || [ "$go_exit" -ne 0 ]; then
  echo "store-live-check: the $store live run is not a pass (go test exited $go_exit)" >&2
  exit 1
fi
if [ ${#missing_contracts[@]} -gt 0 ]; then
  echo "store-live-check: the $store live run holds no passing ${missing_contracts[*]} with its cases, so it is no live contract run" >&2
  exit 1
fi
