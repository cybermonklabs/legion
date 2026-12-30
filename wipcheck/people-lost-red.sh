#!/usr/bin/env bash
# people-lost-red.sh BASE: each walk on BASE's own code, which knows the answer's new member only as a field that nothing reads; prints a few of its failures
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1; T=packages/envoy/internal/dispatch/api/tests/access; keep=$(mktemp -d); cp -r $T/lost_project_test.go $T/lost_project_handlers_test.go $T/testdata "$keep"/
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q origin "$base" || exit 2
git -c advice.detachedHead=false checkout -q -f "$base" -- packages || exit 2
git diff --name-only --diff-filter=A "$base" HEAD -- packages | xargs -r rm -f
cp -r "$keep"/. $T/
perl -0pi -e 's/(\tProjects \[\]string `json:"projects,omitempty"`\n)/$1\tOmittedProjects []string `json:"omitted_projects,omitempty"`\n/' packages/envoy/internal/cipher/oauthwire/oauthwire.go
echo "=== against $base:"; git diff --stat "$base" -- packages | tail -8; cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
go test -tags testhooks -c -o "$keep/access.test" ./internal/dispatch/api/tests/access || exit 1
cd internal/dispatch/api/tests/access || exit 2
for t in $(grep -ho '^func Test[A-Za-z]*' lost_project_test.go lost_project_handlers_test.go | cut -d' ' -f2); do
  "$keep/access.test" -test.run "^$t\$" -test.timeout 20m > "$keep/out" 2>&1; rc=$?
  echo "=== $t rc=$rc: $(grep -c ' before the loss and ' "$keep/out") differences, $(grep -cE 'before the loss and (the handler|2[0-9][0-9] )' "$keep/out") of them open something"
  grep -E 'before the loss and (the handler|2[0-9][0-9] )' "$keep/out" | cut -c1-330 | awk '{k=$2" "$3} !s[k]++' | head -5
  grep -vE ' before the loss and |storetest:' "$keep/out" | cut -c1-500 | tail -4
done
