#!/usr/bin/env bash
# people-latecut.sh: with the closer told of a cut 300 ms late, the old test fails and the new one passes; then the new one 60 times under load
set -uo pipefail; cd packages/envoy; bad=0; P=./internal/cipher/closer/; T='^TestAnAnswerThatComesLateCutsAndFinishesNothing$'
one() { go test -tags testhooks -count=1 -run "$T" $P >/tmp/o.log 2>&1; r=$?; grep -E 'Error:|Messages|should|^ok|^FAIL|--- FAIL' /tmp/o.log | cut -c1-200 | head -8; }
sed -i 's/^\tc\.o\.Cut(cut)$/\ttime.Sleep(300 * time.Millisecond)\n\tc.o.Cut(cut)/' internal/cipher/closer/look.go; git diff --stat | cat
one; echo "LATECUT new test, told late: $r (want 0)"; [ $r = 0 ] || bad=1
sed -i '/"the server to say so"/d' internal/cipher/closer/closer_test.go; one; echo "LATECUT old test, told late: $r (want 1)"; [ $r = 1 ] || bad=1
git checkout -q -- .; go test -tags testhooks -c -o /tmp/closer.test $P; cd internal/cipher/closer; for i in $(seq 1 6); do /tmp/closer.test -test.run "$T" -test.count=10 >/tmp/s$i.log 2>&1 & done
for j in $(jobs -p); do wait $j || { bad=1; echo "LATECUT one of the six failed"; }; done; grep -hE 'Error|--- FAIL|^PASS' /tmp/s?.log | sort | uniq -c
echo "LATECUT_EXIT $bad"; exit $bad
