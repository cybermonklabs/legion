#!/usr/bin/env bash
# people-backlog.sh: a look takes a backlog in portions, a stop that lost nothing says nothing, and two test rows; each red without its change, and the times with 300,000 rows before and after
set -uo pipefail
D=./internal/cipher; E=packages/envoy/internal/cipher/ends/ends.go; K=packages/envoy/internal/cipher/projectaccess/kept.go
here=$(cd "$(dirname "$0")" && pwd)
run() { local n=$1; shift; "$@" 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-500; printf 'BL_%s_EXIT %d\n' "$n" "${PIPESTATUS[0]}"; }
t() { go -C packages/envoy test -tags testhooks -timeout 20m "$@"; }
NEW='^(TestAFreshEndIsFoundBeforeABacklog|TestWhatALookHasClosedStaysClosed|TestALargeBacklogOfAnswersIsFinishedOverSeveralLooks)$'
run NEW_THREE t -count=3 -run "$NEW" $D/ends
run PACKAGES t -count=1 $D/ends $D/projectaccess $D/oauth ./internal/ciphertoken
run TIME_AFTER t -count=1 -v -run '^TestScratchBacklogTakes$' $D/ends
cp $E /tmp/e.keep; cp "$here/people-ends-before.sh" $E
run CONTROL_ENDS_WANTS_1 t -count=1 -run "$NEW" $D/ends
run TIME_BEFORE t -count=1 -v -run '^TestScratchBacklogTakes$' $D/ends
cp /tmp/e.keep $E
python3 - <<'P'
p='packages/envoy/internal/cipher/projectaccess/kept.go'; s=open(p).read()
a='''	if c.kept.unstored.TryAcquire(maxCached) {
		c.kept.unstored.Release(maxCached)
		return nil
	}
'''
assert s.count(a)==1; open(p,'w').write(s.replace(a,''))
P
run CONTROL_STOP_WANTS_1 t -count=1 -run '^TestAwaitKeptWaitsForTheAnswersHandedOutFirst$' $D/projectaccess
