#!/usr/bin/env bash
# people-final813-race.sh: how often the fault that leaves the kept kind no time is caught by the last-moment row, with the old test and the new one, at both limits; then the package, its vet, its Bazel parts and the faults of that test
set -uo pipefail; export GOMAXPROCS=8; bad=0; N=packages/envoy/internal/cipher/natscallout; T=$N/hold_budget_test.go; S=$N/stored_path.go
F=packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-people-question-leaves-the-kept-kind-no-time.patch
cp $T /tmp/new_test.go; cp $S /tmp/stored_path.go; cp packages/envoy/internal/cipher/projectaccess/person.go /tmp/person.go
grep -v 'left the kept kind no time' /tmp/new_test.go > /tmp/old_test.go; cmp -s /tmp/new_test.go /tmp/old_test.go && { echo "no old test"; bad=1; }
go -C packages/envoy test -count=1 ./internal/cipher/natscallout -run '^$' -tags testhooks >/dev/null || bad=1
patch -p1 -s < $F || bad=1
for limit in 200 300; do for v in old new; do
  cp /tmp/${v}_test.go $T; sed "s/memberLimit = 300/memberLimit = $limit/" /tmp/stored_path.go > $S
  go -C packages/envoy test -tags testhooks -count=40 -v -run '^TestASignInWhosePartsTakeAllTheirTimeIsAnsweredWithinItsBudget$/^hold-row-at-once$/^kept-kind-at-the-last-moment$' ./internal/cipher/natscallout >/tmp/r.log 2>&1
  echo "RACE limit=$limit test=$v caught=$(grep -acE '^ +--- FAIL: .*/kept-kind-at-the-last-moment \(' /tmp/r.log) missed=$(grep -acE '^ +--- PASS: .*/kept-kind-at-the-last-moment \(' /tmp/r.log)"
done; done
cp /tmp/new_test.go $T; cp /tmp/stored_path.go $S; cp /tmp/person.go packages/envoy/internal/cipher/projectaccess/person.go; rm -f packages/envoy/internal/cipher/projectaccess/person.go.orig
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./internal/cipher/natscallout; rc=$?; echo "RACE_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=3 ./internal/cipher/natscallout 2>&1 | grep -aE '^(ok|FAIL|panic)|--- FAIL|_test\.go:' | cut -c1-300; rc=${PIPESTATUS[0]}; echo "RACE_PACKAGE_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/why.sh nats-people-kept-kind-outlives-the-sign-in nats-people-kind-counts-on-two-clocks nats-people-kind-takes-the-paths-time nats-people-question-leaves-the-kept-kind-no-time nats-people-question-gets-as-little-time-as-the-kept-kind nats-people-no-time-to-ask-refuses-a-young-answer; rc=$?; echo "RACE_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
git diff --stat; JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //packages/envoy/internal/cipher/natscallout:all; rc=$?; echo "RACE_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "RACE_EXIT $bad"; exit $bad
