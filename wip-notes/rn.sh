# Rehearsal: new numbers on the landed tree, the tests that name them, then the schema comparison with main before the deletion.
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone; T=$TMPDIR/og/rn; rm -rf $T; mkdir -p $T; git archive $(cat $TMPDIR/og/rv/landed) -- packages/envoy bazel docs/site/src/content/docs/dispatch | tar -x -C $T
python3 -I $TMPDIR/og/renumber.py $T 20270102062300; echo "too low a number: exit $?"
python3 -I $TMPDIR/og/renumber.py $T 20270102114711; echo "renumber: exit $?"; python3 -I $TMPDIR/og/renumber.py $T 20270102115213 | head -1; echo "a second time: exit $?"
grep -rn "202701020623\|202701021147" $T | wc -l; gofmt -l $T/packages/envoy/internal/dispatch/store
bash $TMPDIR/og/schema-same.sh $(cat $TMPDIR/og/rv/main) $T
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
(cd $T/packages/envoy && go test -trimpath -tags testhooks ./internal/dispatch/store -count=1 -v -timeout 12m -run '^(TestTheOldPlaces.*|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation|TestContentRowSecurityMigrationMatchesRegistry)$' > $TMPDIR/og/rn-test.log 2>&1); echo "tests exit $?"; grep -E "^(--- |ok|FAIL)" $TMPDIR/og/rn-test.log | cut -c1-150
