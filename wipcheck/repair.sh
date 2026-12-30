#!/usr/bin/env bash
# times the live tests of the CI repair and shows that each still needs its client's 30 s rule
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; unset NO_PROXY no_proxy
bun install --frozen-lockfile > /dev/null 2>&1; echo "=== install rc=$?"
bunx biome check --diagnostic-level=warn --max-diagnostics=none scripts/e2e/session-path-host.ts; echo "=== biome rc=$?"
bun x --no-install tsgo --noEmit -p scripts/e2e/lib; echo "=== types rc=$?"
cd packages/envoy; go vet ./cmd/cipherd; echo "=== vet rc=$?"
one() { echo "=== CASE $1"; go test -count=1 -v -timeout 4m -run "$2" ./cmd/cipherd > /tmp/one.log 2>&1; rc=$?; grep -E '^(---|ok|FAIL)|_test.go:[0-9]+: [^>]|panic' /tmp/one.log | cut -c1-300 | head -14; echo "=== CASE $1 rc=$rc"; }
one as-it-is 'TestAProgramIsBackOnItsPath|TestATypeScriptHost'
f=internal/cipherclient/brokerclient.go
sed -i 's/token.PathProblem == PathTryAgain \&\& again.Before(at) {/again.Before(at) \&\& token.PathProblem == PathTryAgain+"-never" {/' $f; git diff --stat -- $f | cat
one go-asks-at-the-half-life 'TestAProgramIsBackOnItsPath'; git checkout -q -- $f
f=../cipher-client/src/token-client.ts
sed -i 's/token.pathProblem === PATH_TRY_AGAIN ? Math.min(half, landed + PATH_ASK_EVERY_MS) : half;/half;/' $f; git diff --stat -- $f | cat
one host-asks-at-the-half-life 'TestATypeScriptHostIsBackOnItsPath'; git checkout -q -- $f
