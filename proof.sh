set -u; set -o pipefail; export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; mkdir -p "${TMPDIR:=/tmp}"
f() { grep -avE '^go: ' | cut -c1-300 | head -${N:-30}; }
run() { echo "== $1: $3"; (cd $1 && go test -vet=off $2 -count=1 -timeout 280s $3 > $TMPDIR/out 2>&1); echo "exit $?"; grep -aE '^ *--- FAIL|^(ok|FAIL)\s|^panic|_test\.go:[0-9]+: ' $TMPDIR/out | f; }
echo '== vet'; (cd packages/daemon && go vet ./internal/intake ./internal/daemon 2>&1 | f; echo "daemon ${PIPESTATUS[0]}"); (cd packages/envoy && go vet -tags testhooks ./natsconn ./internal/bus ./internal/dispatch/mergebot ./internal/dispatch/delivery ./cmd/listener 2>&1 | f; echo "envoy ${PIPESTATUS[0]}")
run packages/daemon '' ./internal/intake
run packages/envoy '-tags testhooks' ./natsconn
run packages/envoy '-tags testhooks' ./internal/dispatch/mergebot
run packages/envoy '-tags testhooks -skip TestAGateRefusesAStampedServerReadWithoutItsCommit' ./internal/bus
