#!/bin/bash
# run.sh PLAYS FIRST: on each state the known orders, the known seeds and three times PLAYS random orders, a third of them in
# the wide world. Then which of the reviewer's points came up at random, by their pattern. Ends with 0 only if on 1629 the
# points 1a, 1b, 2, 3, 4 and 7 came up, on 1800 B1 and B2, and on 1825 A1, A2 and A4. A3 may come from a planned order.
OVER="the host waits for the role, and nothing has gone for it for longer than any pause|a look has no answer, and it does not go again for longer than its pause|a read goes before the time that the service has named for it|a claim goes before the time that the service has named for it|a release goes before the time that the service has named for it|the rights are refused, and a look goes although the one for that has been answered|new rights have come after a not_allowed, and no claim goes under them|a heartbeat passes without a look, although a claim of the last twelve minutes can still arrive|a role is pending, and no claim goes for longer than its pause|the host hears held after a not_allowed, and no call under rights that allow the role has been answered|the mail is read after a not_allowed, and no call under rights that allow the role has been answered|the host hears that the role is lost, and nobody else has had it since the host asked for it or had it|a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it"
cd "$(dirname "$0")" || exit 1; export GOWORK=off GOFLAGS="-mod=mod $MORE"; bad=()
# The judge on his own scripts first: if one of them fails, nothing after it counts.
mkdir -p judge/out; ( cd judge && $LOCK go test -c -vet=off -o out/sees.test . ) && judge/out/sees.test -test.v > judge/out/sees.log 2>&1
echo "judge $(sha256sum judge/judge_test.go | cut -c1-12), search $(sha256sum s1825/nativeclient/lease_search_test.go | cut -c1-12): $(grep -cE '^    --- PASS' judge/out/sees.log) scripts pass, $(grep -cE '^    --- FAIL' judge/out/sees.log) fail, last line $(tail -1 judge/out/sees.log | cut -c1-40)"
[ "$(tail -1 judge/out/sees.log)" = PASS ] || { grep -E '^    --- FAIL' judge/out/sees.log | cut -c1-200; bad+=("the judge fails on his own scripts"); }
for s in 1629 1800 1825; do
  ( cd s$s && mkdir -p out && $LOCK go test -c -vet=off -o out/s.test ./nativeclient ) || { bad+=("$s does not compile"); continue; }
  cd s$s; echo "######## $s"; sha256sum nativeclient/lease_watch_test.go nativeclient/lease_search_test.go nativeclient/lease.go nativeclient/lease_due.go nativeclient/lease_events.go nativeclient/lease_judge.go | cut -c1-12,65-
  play() { out/s.test -test.v -test.timeout=5h -test.parallel=${PARALLEL:-20} -test.run "$@"; }
  play '^TestLease' -test.skip 'RandomOrders|EveryOrder' > out/scripts.log 2>&1
  EACH=1 SEEDS="$(tr '\n' ' ' < seeds.txt)" play '^TestLeaseRandomOrders' > out/seeds.log 2>&1
  EACH=1 SHARES=${SHARES:-20} PLAYS=$1 FIRST=$2 play '^TestLeaseRandomOrders' > out/random.log 2>&1
  # Once more past the frequent kinds, since each order stops at its first fault and hides what comes after it.
  PASS_OVER="$OVER" EACH=1 SHARES=${SHARES:-20} PLAYS=$1 FIRST=$2 play '^TestLeaseRandomOrdersInAWideWorld' > out/rare.log 2>&1
  for p in scripts seeds random rare; do echo "$p: last line $(tail -1 out/$p.log | cut -c1-60), cut $(grep -c ': CUT ' out/$p.log)"; done
  grep -hoE ': [0-9]+ orders$' out/random.log | awk '{n+=$2} END {print n " random orders played"}'
  python3 ../points.py out/random.log out/rare.log | tee out/points.txt
  python3 ../kinds83.py out | cut -c1-400
  for k in $([ $s = 1629 ] && echo 1a 1b 2 3 4 7 || { [ $s = 1800 ] && echo B1 B2 || echo A1 A2 A4; }); do grep -qE "^ +0x $k " out/points.txt && bad+=("$s: point $k has not come up"); done
  for k in "a claim by force waits for a look, and none goes" "a release goes although the host" "neither a look nor the claim" "does not want, and does not release" "nobody else has it" "its mail does not run" "an answer has named another holder"; do python3 ../shortest.py out/rare.log "$k" 44; done > out/shortest.txt; head -400 out/shortest.txt
  cd ..
done
[ ${#bad[@]} = 0 ] && { echo "ALL STATES SHOW THEIR POINTS"; exit 0; }
printf 'MISSING %s\n' "${bad[@]}"; exit 1
