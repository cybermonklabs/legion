rm -f zz-loop.sh
cd packages/envoy
run() { echo "== $*"; go test -count=1 -timeout 50m -parallel 5 -tags testhooks "$@" > /tmp/w.txt 2>&1; echo "exit $?"; tr -d '\026' < /tmp/w.txt | grep -v "^go: down" | grep -E "^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:|hash to" | grep -v "storetest: dispatch_test_run.* cloned from" | cut -c1-700 | head -120; }
run ./internal/dispatch/refs
run ./internal/dispatch/api/tests/issues
run ./cmd/dispatch-seed
run ./internal/dispatch/docs
run ./internal/dispatch/store/advisorystore
run ./internal/dispatch/statements/...
run ./internal/dispatch/api/tests/rest -run 'TestATakeThat|TestATakeWithout|TestAReceipt|TestTheReceiptOf|TestTheWrittenAnswer|TestASavedTake|TestARefusedSavedTake|TestAPromise|TestAGoneAnswer|TestTheSessions|TestTheDatabaseMovesNoReceiptBack|TestASettle|TestTheEventLogAndTheLiveSocket|TestAPassStopped|TestASweepIsNamed|TestAGoingSweep'
run ./internal/dispatch/api/tests/delivery
run ./internal/dispatch/asof
run ./internal/dispatch/events
run ./internal/dispatch/store/integration
run ./internal/dispatch/api/tests/routes
run ./internal/dispatch/api/tests/search
