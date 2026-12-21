set -uo pipefail
root=$(pwd); base=${RT_SECOND_ROOT:?}
echo "head $(git rev-parse HEAD) base $(git -C "$base" rev-parse HEAD)"
cd "$root/packages/envoy" && go build -o /tmp/head-dispatch ./cmd/dispatch; echo "head build exit $?"
cd "$base/packages/envoy" && go build -o /tmp/base-dispatch ./cmd/dispatch; echo "base build exit $?"
cd "$root/packages/envoy"
/tmp/head-dispatch openapi --check; echo "openapi --check exit $?"
for v in 1 2; do /tmp/head-dispatch routes --version $v > /tmp/head-routes-$v.json; /tmp/base-dispatch routes --version $v > /tmp/base-routes-$v.json; cmp /tmp/head-routes-$v.json /tmp/base-routes-$v.json; echo "routes v$v cmp exit $? ($(wc -c < /tmp/head-routes-$v.json) bytes)"; done
/tmp/head-dispatch settings > /tmp/head-settings.json; /tmp/base-dispatch settings > /tmp/base-settings.json; cmp /tmp/head-settings.json /tmp/base-settings.json; echo "settings cmp exit $?"
cd "$root"
for d in dispatch-openapi dispatch-openapi-v2; do diff -r "packages/contracts/schemas/$d" "$base/packages/contracts/schemas/$d" > /dev/null; echo "entry tree $d diff exit $?"; done
echo "== named tests at head"
(cd packages/envoy && go test -race -count=1 -v -run '^(TestWriteRouteIndexCarriesEveryRouteTheTableHas|TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites)$' ./internal/dispatch/api/ 2>&1 | grep -E '^(--- |ok|FAIL|PASS|panic)'); echo "named tests exit ${PIPESTATUS[0]}"
echo "== control 1: one route's description changed"
f=$(git grep -l 'Description: *"' -- 'packages/envoy/internal/dispatch/api/route_api_v2_*.go' | head -1); echo "file $f"
sed -i '0,/Description: *"/s//Description: "CONTROL /' "$f"; git diff --stat
(cd packages/envoy && go run ./cmd/dispatch openapi --check); echo "control 1 openapi --check exit $? (want non-zero)"
(cd packages/envoy && go run ./cmd/dispatch openapi > /dev/null); echo "control 1 openapi write exit $?"
git diff --stat -- packages/contracts/schemas/dispatch-openapi packages/contracts/schemas/dispatch-openapi-v2; git diff --quiet -- packages/contracts/schemas/dispatch-openapi packages/contracts/schemas/dispatch-openapi-v2; echo "control 1 entry-tree diff exit $? (want 1)"
git checkout -- .
echo "== control 2: one route replaced by another in the index"
f=packages/envoy/internal/dispatch/api/module_routes.go
sed -i '/^func WriteRouteIndexOf(/,/^}/s/^\tcomposed := composedRoutes(routes, nil)$/\tcomposed := composedRoutes(routes, nil)\n\tcomposed[0] = composed[1]/' "$f"; git diff -U0 "$f"
(cd packages/envoy && go test -race -count=1 -v -run '^TestWriteRouteIndexCarriesEveryRouteTheTableHas$' ./internal/dispatch/api/ 2>&1 | grep -E '^(\s*--- |ok|FAIL|\s+route_index_test)' | head -12); echo "control 2 exit ${PIPESTATUS[0]} (want non-zero)"
git checkout -- .
