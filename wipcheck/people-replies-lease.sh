#!/usr/bin/env bash
# people-replies-lease.sh COMMIT: TestAStopThatWinsALeave... on COMMIT with its waits already over their deadline, as after a test that used up the run
set -uo pipefail
x=$(mktemp -d); git worktree add -q --detach "$x/base" "$1" || exit 1
go -C "$x/base/packages/envoy" test -c -tags testhooks -o "$x/t" ./cmd/listener || exit 1
go test -C packages/envoy -c -tags testhooks -o "$x/u" ./cmd/listener || exit 1
for side in base tree; do
b=$x/t d=$x/base; [ $side = tree ] && b=$x/u d=$PWD
for limit in 30050ms 30100ms 30200ms 30400ms 30800ms; do for n in 1 2 3 4 5 6; do
  (cd "$d/packages/envoy/cmd/listener" && "$b" -test.v -test.count 1 -test.timeout $limit -test.run '^TestAStopThatWinsALeaveKeepsNoEvidenceOfTheOldBuildsBinding$' > "$x/o" 2>&1); a=$?
  echo "LEASE $side $limit exit $a $(grep -oE '^--- [A-Z]+' "$x/o" | head -1) nil=$(grep -c 'nil pointer' "$x/o") at=$(grep -oE 'cmd/listener/(lease|receive)[a-z_]*\.go:[0-9]+' "$x/o" | head -3 | paste -sd, ) waited=$(grep -oE 'gave up waiting for [^3]*' "$x/o" | head -1)"
done; done; done
