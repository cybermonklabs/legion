#!/usr/bin/env bash
# people-flake-edge.sh FROM TO STEP REPEATS [ATONCE]: the move there and back with a time limit of the test binary from FROM to TO milliseconds, so that its token request comes at each distance from the test's give-up
set -uo pipefail
from=$1 to=$2 step=$3 repeats=$4 atonce=${5:-2}
printf 'EDGE_HEAD %s\n' "$(git rev-parse HEAD)"
cd packages/envoy
go vet -tags testhooks ./cmd/cipherd; printf 'EDGE_VET_testhooks %d\n' "$?"
go vet ./cmd/cipherd; printf 'EDGE_VET_plain %d\n' "$?"
out=$(mktemp -d)
flags='-X main.nativeGrantBuild=test.native.SESSION.>,_INBOX.> -X github.com/sjawhar/envoy/internal/cipher/natscallout.sessionLifeBuild=5s -X github.com/sjawhar/envoy/internal/cipher/sessionlist.reserveBuild=2s -X github.com/sjawhar/envoy/internal/cipher/sessionpath.fromPathLastsBuild=7s'
go build -tags cipher_test_time_unit -ldflags "$flags" -o "$out/native" ./cmd/cipherd || exit 1
go test -tags testhooks -c -o "$out/cipherd.test" ./cmd/cipherd || exit 1
export TEST_SRCDIR=$out
ENVOY_TEST_BINARIES=$(python3 -I -c '
import json, sys
print(json.dumps([{"command": "cipherd-test-native", "binaries": [{"flags": ["-tags", "cipher_test_time_unit", "-ldflags", sys.argv[1]], "path": "native"}]}]))' "$flags")
export ENVOY_TEST_BINARIES out
cd cmd/cipherd
one() {
  local limit=$1 round=$2 log=$out/$1.$2.log
  "$out/cipherd.test" -test.run '^TestASessionsListOutlivesItsLoginsAndItsMoves$/^a_move_there_and_back$' -test.count=1 -test.v -test.timeout "${limit}ms" >"$log" 2>&1
  local rc=$? what=other
  if [ "$rc" = 0 ]; then what=passed
  elif grep -q 'the problem try_again' "$log"; then what=try_again
  elif grep -q 'gave up waiting' "$log"; then what=gave_up
  elif grep -q 'context deadline exceeded' "$log"; then what=other_deadline; fi
  printf 'EDGE limit %s ms give-up %s ms round %s: %s\n' "$limit" "$((limit * 3 / 4))" "$round" "$what"
}
export -f one
one 60000 warm
for round in $(seq 1 "$repeats"); do for limit in $(seq "$from" "$step" "$to"); do echo "$limit $round"; done; done | xargs -P "$atonce" -L1 bash -c 'one $0 $1' | tee "$out/table"
printf 'EDGE_SUM\n'; sed 's/.*: //' "$out/table" | sort | uniq -c
for log in "$out"/*.log; do
  grep -q -- '--- FAIL' "$log" || continue
  printf 'EDGE_LOG %s\n' "${log##*/}"
  grep -E "could not be told|could not read|_test\.go:[0-9]+: |gave up waiting" "$log" | grep -vE ': > (POST|GET|PUT|CONNECT|DELETE) ' | cut -c1-600 | tail -n 6
done | head -n 150
