#!/bin/bash
# go.sh : compiles my tree with the record's cases and plays all cases once
python3 /legion/scratch/tmp/core62/gaps/v46/builds.py || exit 1
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy
flock --close /legion/scratch/tmp/infra9024-compile6.lock env GOFLAGS="-p=2 -buildvcs=false" GOMEMLIMIT=2GiB go test -vet=off -c -gcflags=-e -overlay /legion/scratch/tmp/core62/gaps/v46/one/o.json -o /legion/scratch/tmp/core62/gaps/v46/part.test ./nativeclient || { echo "build failed"; exit 1; }
cd nativeclient
bash -c "ulimit -v 5000000; exec timeout 60 /legion/scratch/tmp/core62/gaps/v46/part.test -test.run '^Test(Follows|MailCore|Coverage|Inbox|Box|Mailbox|MailJudge|Judge)_' -test.skip EveryOrder -test.timeout 55s -test.v" > /legion/scratch/tmp/core62/gaps/v46/cases.txt 2>&1
echo "exit $?; pass $(grep -c '^--- PASS' /legion/scratch/tmp/core62/gaps/v46/cases.txt), fail $(grep -c '^--- FAIL' /legion/scratch/tmp/core62/gaps/v46/cases.txt)"
grep -E '_test.go:[0-9]+: |^--- FAIL|^panic|^\s+want|goroutine .*running' /legion/scratch/tmp/core62/gaps/v46/cases.txt | grep -v 'orders' | cut -c1-330
[ "$1" = search ] || exit 0
cd /legion/scratch/tmp/core62/gaps; python3 v46/play38.py $PWD/v46/part.test cases $(python3 -c "import json;print(' '.join(b['id'] for b in json.load(open('v46/builds.json'))))") | sed -E "s/TestInbox_|TestMailCore_//g" | cut -c1-900
cd /legion/scratch/tmp/core62/gaps; python3 v46/starts.py $PWD/v46/part.test - | sed -E 's/^\[-\] //'
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient
for t in TestFollows_EveryOrderOfAFewEvents TestBox_RC1_EveryOrderOfFive TestMailCore_EveryOrderOfThreeEventsWhileAnAnswerWaits; do
  bash -c "ulimit -v 5000000; exec timeout 60 /legion/scratch/tmp/core62/gaps/v46/part.test -test.run '^$t\$' -test.timeout 55s -test.v" 2>&1 | grep -E '^(--- |panic)|_test.go' | grep -v ' orders' | cut -c1-300
done
bash -c "ulimit -v 5000000; exec env SECONDS=45 timeout 60 /legion/scratch/tmp/core62/gaps/v46/part.test -test.run '^TestProbeLongMail\$' -test.timeout 58s -test.v" 2>&1 | grep -v '^===' | cut -c1-600
echo searched
