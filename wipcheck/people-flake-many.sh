#!/usr/bin/env bash
# people-flake-many.sh ROUNDS ATONCE CPUS: the test of the session lists alone, ATONCE processes beside each other on CPUS processors, ROUNDS times
set -uo pipefail
rounds=$1 atonce=$2 cpus=$3
printf 'MANY_HEAD %s\n' "$(git rev-parse HEAD)"
cd packages/envoy
go vet -tags testhooks ./cmd/cipherd; printf 'MANY_VET_testhooks %d\n' "$?"
go vet ./cmd/cipherd; printf 'MANY_VET_plain %d\n' "$?"
out=$(mktemp -d)
go test -tags testhooks -c -o "$out/cipherd.test" ./cmd/cipherd || exit 1
allowed=$(taskset -cp $$ | sed 's/.*: //')
some=$(python3 -I -c '
import sys
cpus = []
for part in sys.argv[1].split(","):
    first, _, last = part.partition("-")
    cpus += range(int(first), int(last or first) + 1)
print(",".join(map(str, cpus[:int(sys.argv[2])])))' "$allowed" "$cpus")
printf 'MANY_CPUS allowed %s used %s\n' "$allowed" "$some"
cd cmd/cipherd
one() { "$out/cipherd.test" -test.run "^${CASE:-TestASessionsListOutlivesItsLoginsAndItsMoves}\$" -test.count=1 -test.v -test.timeout 5m >"$out/$1.log" 2>&1; }
export -f one; export out CASE
one warm; printf 'MANY_WARM %d\n' "$?"
began=$SECONDS
seq 1 $((rounds * atonce)) | taskset -c "$some" xargs -P "$atonce" -I{} bash -c 'one {}'
printf 'MANY_TOOK %d s\n' "$((SECONDS - began))"
printf 'MANY_CASE passed %d failed %d\n' "$(grep -lE '^ *--- PASS: .*/a_move_there_and_back' "$out"/*.log | wc -l)" "$(grep -lE '^ *--- FAIL: .*/a_move_there_and_back' "$out"/*.log | wc -l)"
printf 'MANY_FAILS\n'; grep -hE '^ *--- FAIL|^panic' "$out"/*.log | sed 's/ (.*//' | sort | uniq -c
grep -lE '^ *--- FAIL|^panic' "$out"/*.log | while read -r log; do
  printf 'MANY_LOG %s\n' "${log##*/}"
  grep -E "could not be told|could not read|_test\.go:[0-9]+: |said of the paths" "$log" | grep -vE ': > (POST|GET|PUT|CONNECT|DELETE) ' | cut -c1-900 | tail -n 12
done | head -n 400
