#!/usr/bin/env bash
# people-lostnext-slow.sh: the row of the stream whose token loses a project, against a broker whose answer takes 150 ms: as it is, and with the old wait for the question alone
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; B=packages/envoy/internal/ciphertoken/ciphertokentest/brokertokentest.go; S=packages/envoy/internal/dispatch/api/tests/rest/stream_caller_test.go
swap() { python3 -I - "$@" <<'P'
import sys
p,a,b=sys.argv[1:]; s=open(p).read(); assert s.count(a)==1,(p,a,s.count(a)); open(p,'w').write(s.replace(a,b))
P
}
row() { go -C packages/envoy test -race -tags testhooks -count=5 -timeout 15m -v -run "^TestAnEventStreamEndsOnceItsCallersSignInDoes\$/^a_command_run's,_once_its_token_lost_a_project\$" ./internal/dispatch/api/tests/rest >/tmp/row.log 2>&1; rc=$?; grep -aE '^    --- |stream_caller_test\.go:[0-9]+: |^panic|build failed' /tmp/row.log | cut -c1-300; echo "SLOW_$1_EXIT $rc"; }
swap $B 'broker.introspections.Add(1)' 'broker.introspections.Add(1); time.Sleep(150 * time.Millisecond)' || bad=1
grep -q '^	"time"$' $B || swap $B '	"testing"
' '	"testing"
	"time"
' || bad=1
row as_it_is; [ $rc = 0 ] || bad=1
swap $S 'return func() bool { return passed.Load() > asked }' 'return func() bool { return rig.Broker.Count() > asked }' || bad=1
row old_wait; [ $rc = 1 ] || bad=1
git checkout -q HEAD -- $B $S; echo "NEXT_SLOW_EXIT $bad"; exit $bad
