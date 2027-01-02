# Runs inside the Job: the event-cursor test with its repair, and the room test with its whole output.
set -u
cd packages/envoy; P=./internal/dispatch/docs; echo "head $(git rev-parse HEAD)"
python3 - <<'PY'
p='internal/dispatch/docs/background_lock_test.go'; t=open(p).read()
a='	quickRounds(service)\n	appendIssueEvent(t, database)\n	awaitedBlockIndexTick(t, service)\n'
assert t.count(a)==1
t=t.replace(a,'	facts.LetRowsDiffer(t, database.Pool)\n'+a)
i='	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n'
assert t.count(i)==1
t=t.replace(i,i+'	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"\n')
open(p,'w').write(t)
PY
gofmt -l internal/dispatch/docs/background_lock_test.go
go test -c -tags testhooks -o /tmp/docs.test $P || exit 1
cd internal/dispatch/docs
echo "=== cursor $(date +%T)"; /tmp/docs.test -test.count=10 -test.v -test.timeout 8m -test.run '^TestTheEventCursorWaitsForACommentWhoseOwnerIsHeld$' > /tmp/cursor.out 2>&1; echo "=== cursor exit $? $(date +%T)"; grep -E '^(---|    [a-z_]+_test.go|panic|ok|FAIL)' /tmp/cursor.out | cut -c1-400 | head -60
(for i in 1 2 3; do sleep 20; echo "--- sessions at $(date +%T)"; psql "$DISPATCH_TEST_DATABASE_URL" -X -A -F ' | ' -c "select datname, pid, state, wait_event_type, wait_event, pg_blocking_pids(pid) as by, now()-xact_start as xact, left(regexp_replace(query, '\s+', ' ', 'g'),150) q from pg_stat_activity where datname like 'dispatch_test%' order by 1,2"; done) > /tmp/sessions.out 2>&1 &
echo "=== room $(date +%T)"; /tmp/docs.test -test.count=1 -test.v -test.timeout 110s -test.run '^TestAnUnlockedRoomClosesWhileMoreThanEightRoomsWaitForLocks$' > /tmp/room.out 2>&1; echo "=== room exit $? $(date +%T)"; wait
cat /tmp/sessions.out | cut -c1-400; echo "=== room output"; grep -vE ' INFO |level=INFO' /tmp/room.out | cut -c1-600 | head -600
echo "=== room again, three times"; /tmp/docs.test -test.count=3 -test.v -test.timeout 5m -test.run '^TestAnUnlockedRoomClosesWhileMoreThanEightRoomsWaitForLocks$' 2>&1 | grep -E '^(---|ok|FAIL|PASS)'
