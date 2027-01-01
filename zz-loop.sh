set -u
cd packages/envoy
go test -tags testhooks -count 1 -timeout 20m ./internal/dispatch/api/tests/issues -run '^(TestAProjectionRowCommitsOnlyWithItsNode|TestNoMigrationWritesAProjectedTable)$' > /tmp/o.txt 2>&1; echo "exit $?"
grep -E "unresolved|^ *--- FAIL|^ok|^FAIL" /tmp/o.txt | cut -c1-260 | head
