url() { python3 -I -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
V=$TMPDIR/og/rv; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" OG_DSN_NEVER="$(url og_rv_never)" OG_DSN_WHOLE="$(url og_rv_whole)" OG_DSN_FIRST="$(url og_rv_first)"
(cd $TMPDIR/og/rt/packages/envoy && go test -tags "testhooks twobuild" ./cmd/dispatch -count=1 -v -timeout 15m -run '^TestTheRevertServesWhereTheDeletionRan$' > $V/serve.log 2>&1); echo "server: exit $?"
grep -a -E "^ *--- |^ok|^FAIL|^ +(zz_revert_test|twobuild_agreements_test|readyz_test)\.go:[0-9]+: " $V/serve.log | cut -c1-330 | head -40
