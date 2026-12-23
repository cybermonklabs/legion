# shellcheck shell=bash

# Run named tests against PostgreSQL; an empty or skipped set is not a verdict.
engine_go_proof() (
  local file=$1 name=$2
  shift 2
  local root pattern="$1" work log test
  root=$(cd "$(dirname "$file")/../../.." && pwd)
  for test in "${@:2}"; do
    pattern+="|$test"
  done
  if [[ -z ${LEGION_TEST_PG_DSN:-} ]]; then
    printf 'UNKNOWN %s: LEGION_TEST_PG_DSN does not name a test database\n' "$name" >&2
    exit 3
  fi
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-engine-proof.XXXXXXXX")
  log=$work/go-test.jsonl
  if ! (cd "$root/packages/daemon" && go test -p 1 -json -count=1 -run "^($pattern)$" ./internal/daemon) | tee "$log"; then
    printf 'FAIL %s: %s\n' "$name" "$log" >&2
    exit 1
  fi
  for test in "$@"; do
    if ! jq -e -s --arg test "$test" 'any(.[]; .Action == "pass" and .Test == $test)' "$log" >/dev/null; then
      printf 'UNKNOWN %s: no passing test named %s in %s\n' "$name" "$test" "$log" >&2
      exit 3
    fi
  done
  if ! jq -e -s 'all(.[]; .Action != "skip")' "$log" >/dev/null; then
    printf 'UNKNOWN %s: a selected case was skipped in %s\n' "$name" "$log" >&2
    exit 3
  fi
  printf 'PASS %s: %s\n' "$name" "$log"
)
