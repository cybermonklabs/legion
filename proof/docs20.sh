# Runs inside the Job: the repaired docs tests, then the whole package, then the control.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"
cd packages/envoy; P=./internal/dispatch/docs
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 -tags testhooks "$@" $P > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
NAMED='^(TestABlockIndexPassWhoseFirstReadIsAnOlderVersionIndexesOnlyTheListedVersionsText|TestAnUnlockedRoomClosesWhileMoreThanEightRoomsWaitForLocks|TestEachIndexStepWaitsForABusyIssueWithNoConnection|TestOneRereadServesEveryRoomWhileEightLongSettlementsRun|TestTheWindowMembershipRepairEndsBesideADocumentTheIndexLeavesOwed|TestAPassIndexesTheTextOfAVersion.*|TestAPassKeepsTheRows.*|TestABlockWhoseWords.*)$'
python3 - <<'PY'
p='internal/dispatch/docs/block_index_roll.go'; t=open(p).read()
a='	return page, store.LockOwners(ctx, tx, owners...)\n'
assert t.count(a)==1
t=t.replace(a,'	err = store.LockOwners(ctx, tx, owners...)\n	fmt.Printf("PAGE at=%s most=%d safe=%d cursor=%d owners=%v before=%d causes=%v comments=%v next=%d full=%t err=%v\\n", time.Now().Format("05.000"), most, safe, *page.cursor, owners, before, page.causes, page.comments, page.next, page.full, err)\n	return page, err\n')
open(p,'w').write(t)
PY
echo "=== cursor"; go test -tags testhooks -count=3 -v -timeout 10m -run '^TestTheEventCursorWaitsForACommentWhoseOwnerIsHeld$' $P 2>&1 | grep -v 'level=INFO\| INFO ' | tail -80
git checkout -q -- internal/dispatch/docs/block_index_roll.go
part named -timeout 15m -run "$NAMED"
part docs -timeout 75m
sed -i 's/if pass.text == textAhead \&\& !settles \&\& !pass.late {/if false \&\& settles {/' internal/dispatch/docs/block_index_pass.go; git diff --stat | cat
echo "=== control: no index from the version's own text"
go test -json -count=1 -tags testhooks -timeout 10m -run "$NAMED" $P > /tmp/control.json 2>&1; echo "=== control exit $? (must fail)"; python3 /tmp/filter.py /tmp/control.json | grep -E '^(SUMMARY|FAILED|UNFINISHED)'
exit $rc
