rm -f zz-loop.sh; cd packages/envoy
echo "== vet"; for t in testhooks testhooks,multiprocess; do go vet -tags $t ./... 2>&1 | grep -v "^#\|^go: down" | cut -c1-240 | sort -u | head -60; done
run() { n=$1; shift; echo "== $n"; go test -count=1 -tags testhooks -timeout 55m -parallel 5 "$@" > /tmp/o.log 2>&1; echo "exit $?"; grep -E "^ *--- FAIL|^(ok|FAIL|panic)" /tmp/o.log | sort -u | head -60; grep -E "[a-z_]+_test.go:[0-9]+:" /tmp/o.log | grep -vE "storetest: |level=(INFO|WARN|DEBUG)|PROBE" | cut -c1-420 | sort -u | head -60; }
run messagedrop ./internal/dispatch/store/messagedrop
run search ./internal/dispatch/store -run 'KeywordList|MeaningOf|SearchText'
run store ./internal/dispatch/store
run storetest ./internal/dispatch/store/storetest
run openapi ./internal/dispatch/api/tests/routes -run 'OpenAPI|InvocationRefusalSchemas'
run scene ./internal/dispatch/api/tests/conversations -run 'TestACopyForASessionNamesTheHiddenProjectsOfItsItem'
