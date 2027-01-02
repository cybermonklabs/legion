set -u
cd packages/envoy
env | grep -oE '^(DISPATCH_TEST_DATABASE_URL|BROKER_TEST_DATABASE_URL|ENVOY_TEST_NATS_URL|NATS_URL)=' | tr '\n' ' '; echo
A=internal/dispatch/api/access
t() { go test -tags testhooks -count=1 -timeout 15m -run '^(TestAPatchOfAnotherProjectSettingKeepsTheGatedSteps|TestTheGatedStepsWriteTakesTheDecisionsStepAndStoresTheListWithoutIt)$' -v ./internal/dispatch/api/tests/projects/ 2>&1 | grep -E '^(=== RUN|--- |ok|FAIL|PASS|panic)|_test.go:[0-9]+:|cannot|undefined|SKIP' | cut -c1-400; }
echo "== the tree as it is"; t
echo "== control 1: a write of proven_sessions also clears the steps"
sed -i 's/update projects set proven_sessions = \$2$/update projects set proven_sessions = $2, gated_steps = array[]::text[]/' $A/project_proven_sessions.go; git diff --shortstat -- $A; t; git checkout -q -- $A
echo "== control 2: a write of default_repository also clears the steps"
sed -i 's/update projects set default_repo = \$2$/update projects set default_repo = $2, gated_steps = array[]::text[]/' $A/project_default_repository.go; git diff --shortstat -- $A; t; git checkout -q -- $A
echo "== the published descriptions, written again"
go run -tags testhooks ./cmd/dispatch openapi > /tmp/openapi.out 2>&1; echo "exit $?"; tail -3 /tmp/openapi.out | cut -c1-300; git status --short -- ../contracts . | head; echo "changed files: $(git status --short -- ../contracts . | wc -l)"
echo "== vet"
go vet -tags testhooks ./internal/dispatch/api/core ./internal/dispatch/api/access ./internal/dispatch/api/issues ./internal/dispatch/reviewer ./internal/dispatch/displaymodel ./internal/dispatch/inbox/inboxsql ./internal/dispatch/api/tests/projects ./internal/dispatch/api/tests/issuestate; echo "vet exit $?"
