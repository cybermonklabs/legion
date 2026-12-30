#!/usr/bin/env bash
# people-lost-red.sh BASE [PATCH [TESTS]]: with PATCH laid over BASE, and of the tests only those that match TESTS; each walk on BASE's own code, which knows the answer's new member only as a field that nothing reads; prints a few of its failures
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1; T=packages/envoy/internal/dispatch/api/tests/access; keep=$(mktemp -d); cp -r $T/lost_project_test.go $T/lost_project_handlers_test.go $T/lost_project_actor_test.go $T/testdata "$keep"/
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q origin "$base" || exit 2
git -c advice.detachedHead=false checkout -q -f "$base" -- packages || exit 2
git diff --name-only --diff-filter=A "$base" HEAD -- packages | xargs -r rm -f
cp -r "$keep"/. $T/
[ -z "${2:-}" ] || git apply "$2" || exit 2
perl -0pi -e 's/(\tProjects \[\]string `json:"projects,omitempty"`\n)/$1\tOmittedProjects []string `json:"omitted_projects,omitempty"`\n/' packages/envoy/internal/cipher/oauthwire/oauthwire.go
sed -i 's/tour\.BrokerTokens\.Says(token, answer)/tour.BrokerSays(token, answer)/' packages/envoy/internal/dispatch/api/apitest/testserver/routes_v2_tour_misc.go
echo "=== against $base:"; git diff --stat "$base" -- packages | tail -8; cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
python3 -I - internal/dispatch/api/tests/access/lost_project_actor_test.go <<'CUT'
import re, sys
text = open(sys.argv[1]).read()
for name in ("TestAnActorNamesNoProjectThatItsTokenLost",):
    text = re.sub(r"func " + name + r"\(.*?\n}\n", "", text, flags=re.S)
text = text.replace('\t"slices"\n', "").replace('\t"github.com/sjawhar/envoy/internal/dispatch/api/core"\n', "")
open(sys.argv[1], "w").write(text)
CUT
go test -tags testhooks -c -o "$keep/access.test" ./internal/dispatch/api/tests/access || exit 1
cd internal/dispatch/api/tests/access || exit 2
for t in $(grep -hoE '^func Test[A-Za-z0-9]*' lost_project_test.go lost_project_handlers_test.go lost_project_actor_test.go | cut -d' ' -f2 | grep -E "${3:-.}"); do
  "$keep/access.test" -test.run "^$t\$" -test.timeout 20m > "$keep/out" 2>&1; rc=$?
  echo "=== $t rc=$rc: $(grep -c ' before the loss and ' "$keep/out") differences, $(grep -cE 'before the loss and (the handler|2[0-9][0-9] )' "$keep/out") of them open something"
  grep -E 'before the loss and (the handler|2[0-9][0-9] )|repeats the report|the token reads the projects' "$keep/out" | cut -c1-330 | awk '{k=$2" "$3} !s[k]++' | head -5
  grep -vE ' before the loss and |storetest:' "$keep/out" | cut -c1-500 | tail -4
done
[ -z "${4:-}" ] || { cd - >/dev/null; go vet ./... ; echo "=== vet none rc=$?"; go vet -tags testhooks ./...; echo "=== vet testhooks rc=$?"; go test -tags testhooks -timeout 60m $4 2>&1 | grep -E '^(ok|FAIL|panic|--- FAIL)|^ *--- FAIL|_test\.go:[0-9]+: ' | grep -v 'storetest:' | cut -c1-300 | tail -60; echo "=== packages rc=${PIPESTATUS[0]}"; }
