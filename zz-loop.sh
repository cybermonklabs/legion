cd packages/envoy
go test -tags testhooks ./internal/dispatch/api/tests/delivery -run 'TestFinishedTaskWindowStopsAfterEnoughPositionalTasks' -v -count=1 > /tmp/t 2>&1; echo "exit $?"; grep -E '^ *(---|panic|ok|FAIL)|_test.go:' /tmp/t | cut -c1-300 | head
cd ../..
echo ENDFX
