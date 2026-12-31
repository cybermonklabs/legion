#!/usr/bin/env bash
# caps.sh: times the five cases that went over 60 s, on the head of #17954 and on its own main, in turns on one machine.
#   head  this commit (797512a6 with this directory)
#   main  the same tree with back.patch, which is git diff 797512a6 1315e65f
# Laid down before the run: calls in the order head main main head; within a call the two graph cases first, then the three of issues.
# A case is slower on head when the sum of its two times is 1.1 times that of main or more.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
base=internal/dispatch/api/tests
copies=$(mktemp -d); trap 'rm -rf -- "$copies"' EXIT
echo "processor = $(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo), $(grep -c '^processor' /proc/cpuinfo) in the machine"
mkdir "$copies/main"
tar -C "$root" --exclude=./.git --exclude='./zz-*' -cf - . | tar -C "$copies/main" -xf - || exit 5
(cd "$copies/main" && patch -p1 --fuzz=0 <"$root/zz-caps/back.patch") || { echo "BAD: back.patch does not apply"; exit 5; }
declare -A where=([head]=$root [main]=$copies/main)
graph='^(TestEveryReadAnswersTheSameWithAndWithoutABlocksOwnValues|TestEveryReadOfBlocksWithoutTheirOwnValuesAnswersTheSameOnARestoredCopy)$'
issues='^(TestTheIssueListContinuationRefusesInTheSpecsOrder|TestACloseCountsAPassOnlyForTheWordsOfItsCheck|TestWithProvenSessionsOnlyAPersonOrTheControllerTakesWorkOutOfALegionTree)$'
for state in head main; do
  for part in graph issues; do
    (cd "${where[$state]}/packages/envoy" && go test $(scripts/nats-server-stamp.sh) -tags testhooks -c -o "$copies/$state-$part.test" "./$base/$part") || { echo "BAD: $state $part does not compile"; exit 5; }
  done
done
bad=0 call=0
for state in head main main head; do
  call=$((call + 1))
  for part in graph issues; do
    log=/work/out/caps-$call-$state-$part.log
    echo "CALL $call state=$state part=$part start=$(date -u +%TZ) load=$(cut -d' ' -f1 /proc/loadavg)"
    (cd "${where[$state]}/packages/envoy/$base/$part" && "$copies/$state-$part.test" -test.v -test.count=1 -test.timeout=40m -test.run "${!part}") >"$log" 2>&1 || { bad=1; echo "BAD: call $call $state $part"; grep -aE '_test.go:[0-9]+:' "$log" | grep -v 'cloned from' | tail -n 8 | cut -c1-300; }
    grep -aE '^--- (PASS|FAIL|SKIP)' "$log"
  done
done
echo "CAPS done, bad=$bad"; exit $bad
