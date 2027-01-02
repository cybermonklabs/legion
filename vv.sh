export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
F=packages/envoy/internal/dispatch/refs/closure_purpose_test.go
L=TestTheLinksSetOnPurposeAreReadWithoutPassingOverAMention
t() { go -C packages/envoy test -tags testhooks ./internal/dispatch/refs -run "^$L\$" -count=$1 2>&1 | grep -E '^\s*--- |^(ok|FAIL|panic)|passed over|passes over|_test.go:' | grep -vE 'level=|storetest:' | cut -c1-260; }
echo "VV main $(git rev-parse HEAD)"
psql "$DISPATCH_TEST_DATABASE_URL" -Atc "select name, setting from pg_settings where name like 'autovacuum%' and name in ('autovacuum','autovacuum_naptime')" 2>&1 | head
for v in 'vacuum refs' 'vacuum refs, comment_block_refs'; do
  git checkout -q $F; sed -i "s/^\t\t\`analyze refs, comment_block_refs\`,\$/&\n\t\t\`$v\`,/" $F; git diff --stat; echo "VV with $v"; t 2
done
git checkout -q $F; echo "VV as it is"; t 2
true
