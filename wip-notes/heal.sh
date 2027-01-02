cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
t() { (cd packages/envoy && go test -tags testhooks ./internal/dispatch/store -count=1 -v -timeout 12m -run "$1" > $TMPDIR/og/heal-$2.log 2>&1); echo "== $2: exit $?"; grep -a -E "^ *--- |^ok|key fill lacks" $TMPDIR/og/heal-$2.log | cut -c1-230; }
gofmt -l packages/envoy/internal/dispatch/store
(cd packages/envoy && go vet -tags testhooks ./internal/dispatch/store); echo "vet exit $?"
(cd packages/envoy && go vet ./internal/dispatch/store); echo "vet without the tag exit $?"
(cd packages/envoy && go build -o $TMPDIR/og/server.bin ./cmd/dispatch); echo "server build exit $?"; rm -f $TMPDIR/og/server.bin
t '^(TestTheKeyFill.*|TestTheOldPlacesGoWhileTheKeyFillRuns|TestContentRowSecurityMigrationMatchesRegistry|TestTheStepOfThreadFollows.*|TestTheDatabaseHoldsWhatTheGeneratorRenders)$' after
B="bazel --output_user_root=$TMPDIR/bazel --host_jvm_args=-Xmx1536m"; $B test --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 //packages/envoy:squawk_migrations > $TMPDIR/og/heal-b.log 2>&1; echo "lint exit $?"; grep -a -E "^//.*(PASSED|FAILED)|ERROR" $TMPDIR/og/heal-b.log | cut -c1-160; $B shutdown 2>/dev/null
