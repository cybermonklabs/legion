#!/usr/bin/env bash
# people-lostissued8-go.sh, after the merge of #19316: the vets, the packages that build or read the viewer's argument, the own tests of the follow-up after the join, and the planted fault of the rule
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
echo "ISSUED_TREE $(git rev-parse 'HEAD^{tree}')"
bad=0; done_() { echo "ISSUED_$1_EXIT $2"; [ "$2" = 0 ] || bad=1; }
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -20; done_ "VET_${tag// /_}" "${PIPESTATUS[0]}"; done
D=./internal/dispatch
go -C packages/envoy test -tags testhooks -count=1 -p 2 -timeout 30m -v $D/access/... $D/model/... $D/api/core/... $D/api/issues/... $D/goingrun/... $D/inbox/... $D/asks/... $D/refs/... $D/cipher/... $D/api/tests/going/... $D/api/tests/conversations/... $D/api/tests/access/... > /tmp/t.log 2>&1; rc=$?
grep -aE '^(ok|FAIL|panic|#)|^ *--- FAIL' /tmp/t.log | cut -c1-240 | head -120
for f in $(grep -aoE '^ *--- FAIL: [^ ]+' /tmp/t.log | awk '{print length($3), $3}' | sort -rn | cut -d' ' -f2 | head -12); do echo "-- of $f"; awk -v f="$f" '/^=== (RUN|CONT|NAME|PAUSE)/{on=($3==f)} on && /_test.go:|^        /' /tmp/t.log | grep -vE 'cloned from|level=INFO' | cut -c1-600 | head -12; done
done_ PACKAGES $rc
bash wipcheck/people-lostnext8-own.sh; done_ OWN $?
bash wipcheck/why.sh nats-loss-question-reads-the-short-list; done_ FAULT $?
echo "ISSUED_GO_EXIT $bad"; exit $bad
