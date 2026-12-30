#!/bin/bash
# last.sh : the final state: cases, each start, the other searches, the random one; then the same search on snap-1, each finding alone
S=/legion/scratch/tmp/core62/gaps/v46; T=/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy
build() { cd $T; flock --close /legion/scratch/tmp/infra9024-compile6.lock env GOFLAGS="-p=2 -buildvcs=false" GOMEMLIMIT=2GiB go test -vet=off -c -gcflags=-e -overlay "$1" -o "$2" ./nativeclient; echo "compiled $? $2"; }
one() { bash -c "ulimit -v 5000000; exec env SECONDS=45 timeout 60 $S/part.test -test.run '$1' $2 -test.timeout 58s -test.v" 2>&1; }
python3 $S/builds.py; build $S/one/o.json $S/part.test; cd $T/nativeclient
one '^Test(Follows|MailCore|Coverage|Inbox|Box|Mailbox|MailJudge|Judge)_' '-test.skip EveryOrder' > $S/last-cases.txt
echo "cases: pass $(grep -c '^--- PASS' $S/last-cases.txt), fail $(grep -c '^--- FAIL' $S/last-cases.txt)"; grep -E '_test.go:[0-9]+: |^--- FAIL|^panic' $S/last-cases.txt | grep -v orders | cut -c1-300
cd $S; python3 starts.py $S/part.test - ; cd $T/nativeclient
for t in TestFollows_EveryOrderOfAFewEvents TestBox_RC1_EveryOrderOfFive TestMailCore_EveryOrderOfThreeEventsWhileAnAnswerWaits TestProbeLongMail; do one "^$t\$" '' | grep -E '^(--- |panic|\s+after:)|_test.go' | grep -v ' orders,' | cut -c1-600; done
for id in rate-1 v38-27; do python3 $S/play38.py $S/part.test cases $id; done; python3 $S/starts.py $S/part.test rate-1
echo "new state done"
build $S/snap1/o.json $S/snap1.test; cd $S
H='at log place'; A='^at_host names'; P='^the answered place is'; D='read to its end'; N='where neither a page ends'; K='has ended and is taken again'
for only in "damaged|$H|$A|$P|$N|$K" "log place|$A|$P|$D|$N|$K" "at_host|$H|$P|$D|$N|$K" "dropped page|$H|$A|$P|$D|$K" "answered place|$H|$A|$D|$N|$K" "given again|$H|$A|$P|$D|$N" "crash|$H|$A|$P|$D|$N|$K"; do
  MUTE="${only#*|}" python3 starts.py $S/snap1.test - | sed "s/^\[-\]/[${only%%|*}]/"
done
echo done
