set -u
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
L=/legion/scratch/tmp/talks
echo "== vet"; for p in ./internal/dispatch/marks/ ./internal/dispatch/inbox/... ./internal/dispatch/api/core/... ./internal/dispatch/api/inbox/ ./internal/dispatch/api/conversations/ ./internal/dispatch/api/tests/inbox/ ./internal/dispatch/api/tests/conversations/ ./internal/dispatch/api/tests/sight/ ./internal/dispatch/api/tests/access/ ./internal/dispatch/api/tests/rest/ ./internal/dispatch/store/... ./checks/marks/ ./loadtest/ ./cmd/dispatch-seed/; do go vet -tags testhooks $p 2>&1 | grep -v '^#' ; done | head -40
echo "== checks"; go test -tags testhooks -count=1 ./checks/marks 2>&1 | tail -15
echo "== render"; go test -tags testhooks -count=1 ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security > $L/join-render.log 2>&1; tail -3 $L/join-render.log
git status --short internal/dispatch/store/migrations; git diff --stat HEAD -- internal/dispatch/store/migrations/20270102084506_dismissed_conversations_leave_the_key_fill.up.sql
