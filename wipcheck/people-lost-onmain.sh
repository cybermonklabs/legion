#!/usr/bin/env bash
# people-lost-onmain.sh BASE: the walk of the tokens that never listed a project, and the tests of the open sockets, on BASE's own code, which knows the answer's new member only as a field that nothing reads
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1; T=packages/envoy/internal/dispatch/api/tests/access; keep=$(mktemp -d); cp $T/lost_project_test.go $T/lost_project_sockets_test.go "$keep"/
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q origin "$base" || exit 2
git diff --name-only --diff-filter=A "$base" HEAD -- packages | xargs -r rm -f
git -c advice.detachedHead=false checkout -q -f "$base" -- packages || exit 2
cp "$keep"/*.go $T/
perl -0pi -e 's/(\tProjects \[\]string `json:"projects,omitempty"`\n)/$1\tOmittedProjects []string `json:"omitted_projects,omitempty"`\n/' packages/envoy/internal/cipher/oauthwire/oauthwire.go
echo "=== against $base:"; git diff --stat "$base" -- packages | tail -4
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
for k in 'TestATokenThatNeverNamedAProjectIsHeldToNone' 'TestAnOpenSocketClosesOnce'; do
  go test -tags testhooks -count=1 -timeout 180s -v -run "$k" ./internal/dispatch/api/tests/access 2>&1 | grep -aE '^\s*(---|ok|FAIL|panic|#)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | grep -v 'storetest\|cloned from' | cut -c1-500 | head -60; echo "=== on main: $k rc=${PIPESTATUS[0]}"
done
