export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-mod=readonly
cd packages/daemon || exit 1
echo "== $(git rev-parse HEAD 2>/dev/null) base: the entry test alone, 40 times"
go test -vet=off -count=40 -timeout 1200s ./internal/daemon -run '^TestAClaimWorkingAnEarlierEntryIsSentItsRowsEntryOnceThatTaskIsRetired$' >/tmp/e.log 2>&1; echo "exit $?"
grep -c '^--- FAIL' /tmp/e.log; grep -E '_test.go:[0-9]+:|^ok|^FAIL' /tmp/e.log | cut -c1-260 | sort | uniq -c | head
files="outbox_*_test.go outbox_test.go catch_up_*_test.go kept_*_test.go notice_*_test.go"
names=$(cd internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+\(t \*testing\.T\)' $files | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -)
for run in 1 2 3; do
echo "== base: its neighbours in one process, run $run"
go test -vet=off -count=1 -timeout 1500s ./internal/daemon -run "^($names)$" >/tmp/n.log 2>&1; echo "exit $?"
grep -E '^ *--- FAIL|^ok|^FAIL|_test.go:[0-9]+:' /tmp/n.log | cut -c1-300 | head -12
done
echo "== done"
