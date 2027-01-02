set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1
: "${BASE:?set BASE to the main side of the merge}"; base=$BASE
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git cat-file -e $base^{commit} || git fetch --quiet --filter=blob:none origin $base; head=$(git rev-parse HEAD); d=packages/envoy/internal/dispatch/processes; g=packages/envoy/internal/dispatch/api/tests/going
put() { printf '%s' "$ZP" | base64 -d | gunzip > $d/zz_prune_test.go; printf '%s' "$ZG" | base64 -d | gunzip > $g/zz_going_test.go; }
run() { name=$1 want=$2 pattern=$3 dir=$4; (cd packages/envoy && go test -count=1 -tags testhooks -timeout 20m -v -run "$pattern" ./$dir) > /tmp/$name.log 2>&1; rc=$?; echo "RUN-SET $name at $(git rev-parse --short=10 HEAD) exit=$rc want=$want"; grep -E '_test.go:[0-9]+:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|#)|\.go:[0-9]+:[0-9]+:' /tmp/$name.log | grep -v 'cloned from' | cut -c1-420 | tail -60; }
put
run going-head 0 '^TestZTGoingRunOfAReadRow$' internal/dispatch/api/tests/going
[ -n "${SKIP_PRUNE:-}" ] || run prune-head 0 '^(TestZTAReadmission|TestAReadmissionBesideAPrune)' internal/dispatch/processes
if [ -z "${SKIP_PRUNE:-}" ]; then
python3 -I - $d/processes.go <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
cte="""		), recording as (
			insert into server_process_session_recording (instance, session_recording)
			select instance, $12::bigint from registered
			on conflict (instance) do nothing
		)
		insert into server_process_search_upkeep (instance)
		select instance from registered
		on conflict (instance) do nothing`,"""
assert s.count(cte)==1
s=s.replace(cte,"""		)
		select instance, $12::bigint from registered`,""")
at="	if _, err := tx.Exec(ctx, `\n\t\twith registered as (\n\t\t\tinsert into server_processes (instance, commit"
assert s.count(at)==1
s=s.replace(at,"""	for _, early := range []string{
		`insert into server_process_session_recording (instance, session_recording) values ($1, 1) on conflict (instance) do nothing`,
		`insert into server_process_search_upkeep (instance) values ($1) on conflict (instance) do nothing`,
	} {
		if _, err := tx.Exec(ctx, early, id); err != nil {
			return nil, err
		}
	}
"""+at)
open(p,'w').write(s)
PY
git diff --stat
run control-prune 1 '^(TestZTAReadmission|TestAReadmissionBesideAPrune)' internal/dispatch/processes
fi
git checkout --quiet -- $d/processes.go; rm -f $d/zz_prune_test.go $g/zz_going_test.go
run delivery-columns-head 0 '^(TestAChangedEventKeepsItsDeliveryAndRefreshesItsSchedule|TestAControllerFeedEventHasItsStateAndItsPlaceInTheQueue|TestTheColumnDropRefusesADatabaseWhoseOlderSearchWorkWaits|TestTheColumnDropRefusesAHeldReaderWithoutPartialChange|TestTheEventLogHoldsNoDeliveryColumn)$' internal/dispatch/store
run delivery-columns-head-again 0 '^(TestAChangedEventKeepsItsDeliveryAndRefreshesItsSchedule|TestAControllerFeedEventHasItsStateAndItsPlaceInTheQueue|TestTheColumnDropRefusesADatabaseWhoseOlderSearchWorkWaits|TestTheColumnDropRefusesAHeldReaderWithoutPartialChange|TestTheEventLogHoldsNoDeliveryColumn)$' internal/dispatch/store
git checkout --quiet $base && put && rm -f $d/zz_prune_test.go
run control-going-base 1 '^TestZTGoingRunOfAReadRow$' internal/dispatch/api/tests/going
run delivery-columns-main 0 '^(TestAChangedEventKeepsItsDeliveryAndRefreshesItsSchedule|TestAControllerFeedEventHasItsStateAndItsPlaceInTheQueue|TestTheColumnDropRefusesADatabaseWhoseOlderSearchWorkWaits|TestTheColumnDropRefusesAHeldReaderWithoutPartialChange|TestTheEventLogHoldsNoDeliveryColumn)$' internal/dispatch/store
run delivery-columns-main-again 0 '^(TestAChangedEventKeepsItsDeliveryAndRefreshesItsSchedule|TestAControllerFeedEventHasItsStateAndItsPlaceInTheQueue|TestTheColumnDropRefusesADatabaseWhoseOlderSearchWorkWaits|TestTheColumnDropRefusesAHeldReaderWithoutPartialChange|TestTheEventLogHoldsNoDeliveryColumn)$' internal/dispatch/store
