#!/usr/bin/env bash
# people-s5-racecmp.sh BASE ROUNDS: the slow-reading, upgrade and tunnel tests with the race detector, on BASE and on this state by turns; then the rows of the join's rule
set -uo pipefail; export GOMAXPROCS=12; base=$1; rounds=$2
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags origin "$base"
d=$(mktemp -d)/base; git worktree add -q --detach "$d" "$base" || exit 1
for s in base here; do w=$PWD; [ $s = base ] && w=$d; (cd "$w/packages/envoy/internal/cipher/proxy" && go test -tags testhooks -race -c -o /tmp/race-$s.test . 2>&1 | grep -v downloading); ls -la /tmp/race-$s.test | cut -c1-80; done
R='Tunnel|Connect|CONNECT|Carried|Carry|Watch|OpenCall|TenSeconds|TenMinutes|Reading|Leaves|Cut|Forward|Grid'
for ((i = 1; i <= rounds; i++)); do for s in base here; do
  w=$PWD; [ $s = base ] && w=$d
  (cd "$w/packages/envoy/internal/cipher/proxy" && /tmp/race-$s.test -test.run "$R" -test.v -test.timeout 240s >/tmp/rc-$s$i.log 2>&1); echo "RACE_EXIT $s $i $? passed $(grep -c '^--- PASS' /tmp/rc-$s$i.log) races $(grep -c 'DATA RACE' /tmp/rc-$s$i.log)"
  grep -aE '^\s*--- FAIL' /tmp/rc-$s$i.log | head -4 | cut -c1-220; grep -a 'gave up waiting' /tmp/rc-$s$i.log | head -2 | cut -c1-2600
done; done
for ((i = 1; i <= 4; i++)); do for s in base here; do
  w=$PWD; [ $s = base ] && w=$d
  for j in 1 2 3 4 5 6 7 8; do (cd "$w/packages/envoy/internal/cipher/proxy" && GOMAXPROCS=2 /tmp/race-$s.test -test.run 'TestAGrantThatChangesDuringAReadingEndsTheCallsThatDependOnIt' -test.timeout 90s >/tmp/st-$s$i$j.log 2>&1; echo "STRESS $s $i$j $?" >>/tmp/stress.txt) & done; wait
done; done; sort /tmp/stress.txt | awk '{n[$2" exit "$4]++} END{for(k in n) print "STRESS", k, n[k]}'
grep -ah 'gave up waiting' /tmp/st-*.log | head -4 | cut -c1-2600
bash wipcheck/people-s5-rows.sh
