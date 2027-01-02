set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
T='^(TestNoWriteOfAnotherProcessWaitsForTwoLaterBatches|TestTheStepsOfAPassLetTheWritesGoFirstForOneTime)$'
part pass -tags testhooks -timeout 20m -count=10 -run "$T" $S
part keys -tags testhooks -timeout 20m -run 'TestTheKeysOfALongList|TestThousands|Long' $D/refs
sed -i 's/^\t\tpass.giveBack(held)$/\t\t_ = held/' $S/background.go; git diff --stat; part control -tags testhooks -timeout 20m -run "$T" $S; git checkout -q -- .
go vet -tags testhooks $S/... $D/refs/ $D/docs/ > /tmp/vet.out 2>&1; echo "=== vet exit $? $(date +%T)"; head -20 /tmp/vet.out
part turns -tags testhooks -timeout 40m -run 'Turn|Step|Write|Background|Pass|Lock|Hold|Queue|Line' $S
part docs -tags testhooks -timeout 40m -run 'Block|Batch|Pass|Index|Lock|Step|Settle|Window|Excerpt|Moved' $D/docs
echo "=== all ran $(date +%T), rc $rc"; exit $rc
