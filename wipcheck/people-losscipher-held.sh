#!/usr/bin/env bash
# people-losscipher-held.sh: the wait tests of the api package with the second look, the two new tests without it, vet in three modes, the planted fault
set -uo pipefail; export GOMAXPROCS=12; F=packages/envoy/internal/cipher/api/handlers_requests.go; NEW='TestAHeldRead(IsCheckedAgainWhenItsWaitEnds|AfterALossDoesNotSayThatTheRequestMoved)$'
for tags in '' testhooks 'testhooks multiprocess'; do go -C packages/envoy vet -tags "$tags" ./internal/cipher/api/... >/tmp/v.log 2>&1; rc=$?; cut -c1-300 /tmp/v.log | head -30; echo "HELD_VET_EXIT $rc [$tags]"; done
bash wipcheck/people-memory-red.sh 'TestReadRequest|TestAHeldRead|TestASessionsRoutesAnswer|TestASessions' ./internal/cipher/api; echo "HELD_GREEN_END"
cp $F /tmp/new.go; python3 - "$F" <<'P'
import sys
p=sys.argv[1]; s=open(p).read()
def r(a,b):
    global s
    assert s.count(a)==1,a[:50]; s=s.replace(a,b)
r('	waited, heldByJudge := false, false\n','	first, heldByJudge := true, false\n')
r('		if !waited {\n			heldByJudge = judging\n		}\n','		if owner != caller {\n			return requests.Request{}, requests.ErrNotOwner\n		}\n		if first {\n			first, heldByJudge = false, judging\n		}\n')
r('		if owner != caller || state != "pending"','		if state != "pending"')
i=s.index('			if waited {\n'); e=s.index('			return s.deps.Machine.Get(ctx, id)\n',i); s=s[:i]+s[e:]
r('		case <-step.C():\n			waited = true\n','		case <-step.C():\n')
open(p,'w').write(s)
P
git diff --stat -- $F; git hash-object $F; bash wipcheck/people-memory-red.sh "$NEW" ./internal/cipher/api; echo "HELD_RED_END"; cp /tmp/new.go $F; git status --short -- packages | head
bash wipcheck/why.sh nats-loss-held-read-checks-once; echo "FAULTS_EXIT $?"
