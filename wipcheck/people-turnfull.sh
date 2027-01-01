#!/usr/bin/env bash
# people-turnfull.sh: the test of the full queue, eleven seconds late, in its old and its new form, then the new form as it is
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; f=packages/envoy/internal/dispatch/store/turn_test.go; bad=0
one() { go -C packages/envoy test -tags testhooks -count=${3:-1} -timeout 3m -run '^TestTheRequestPastTheQueuesLengthIsRefusedAndABackgroundWriterIsNot$' ./internal/dispatch/store 2>&1 | grep -aE '^(--- |ok|FAIL|panic)|turn_test.go' | cut -c1-260 | head -6; rc=${PIPESTATUS[0]}; echo "=== $1 exit $rc, want $2"; { [ "$rc" = 0 ] && [ "$2" = green ]; } || { [ "$rc" != 0 ] && [ "$2" = red ]; } || bad=1; }
cp $f /tmp/repaired
one "the new form" green 20
python3 -I - "$f" new <<'P'
import sys; p=sys.argv[1]; s=open(p).read(); l='\tprocess.awaitCounts("as many requests as may wait", turnCounts{inMemory: limits.Requests, working: 1})\n'; assert s.count(l)==1; open(p,'w').write(s.replace(l,l+'\ttime.Sleep(11 * time.Second)\n'))
P
one "the new form, 11 s late" green
sed -i 's/limits.Wait = time.Minute/limits.Wait = 10 * time.Second/' $f
one "the old wait, 11 s late" red
cp /tmp/repaired $f; echo "TURNFULL_EXIT $bad"; exit $bad
