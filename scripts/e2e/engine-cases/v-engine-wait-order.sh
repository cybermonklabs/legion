#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
case "$#:${1:-}" in
  0:) ;;
  1:--person-answer) exec bash "$root/scripts/e2e/engine-cases.sh" dispatch/wait-person-answer ;;
  1:--test-first) exec bash "$root/scripts/e2e/engine-cases.sh" dispatch/wait-child-status-test-first ;;
  *) printf 'Usage: engine-cases.sh v-engine-wait-order [--person-answer | --test-first]\n' >&2; exit 2 ;;
esac
if [[ -z ${LEGION_TEST_PG_DSN:-} ]]; then
  printf 'UNKNOWN v-engine-wait-order: LEGION_TEST_PG_DSN does not name a test database\n' >&2
  exit 3
fi
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-wait-order.XXXXXXXX")
log=$work/go-test.jsonl
if ! (cd "$root/packages/daemon" && go test -p 1 -json -count=1 -run '^TestEngineWaitOrder' ./internal/daemon) | tee "$log"; then
  printf 'FAIL v-engine-wait-order: %s\n' "$log" >&2
  exit 1
fi
if ! jq -e -s '
  any(.[]; .Action == "pass" and .Test == "TestEngineWaitOrderE5/merger-any-entry") and
  any(.[]; .Action == "pass" and .Test == "TestEngineWaitOrderE5/merger-exact-entry") and
  any(.[]; .Action == "pass" and .Test == "TestEngineWaitOrderE5/close-basis-a1") and
  any(.[]; .Action == "pass" and .Test == "TestEngineWaitOrderE5/close-basis-a2") and
  all(.[]; .Action != "skip" or .Test == null)
' "$log" >/dev/null; then
  printf 'UNKNOWN v-engine-wait-order: no complete wait-order test result in %s\n' "$log" >&2
  exit 3
fi
printf 'PASS v-engine-wait-order: %s\n' "$log"
