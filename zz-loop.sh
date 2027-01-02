set -u
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:api 2>&1 | tail -1)
for p in contracts envoy-client; do (cd packages/$p && bunx tsc --noEmit > /tmp/o 2>&1; echo "== tsc $p exit $?"; head -5 /tmp/o); done
F=$(git diff --name-only db968c52787e514c6bf0ed13c0e7250cb712cf67 HEAD | grep -E '\.(ts|tsx|json)$'); bunx biome check --diagnostic-level=warn $F > /tmp/o 2>&1; echo "== biome exit $?"; tail -5 /tmp/o
for f in $(git diff --name-only db968c52787e514c6bf0ed13c0e7250cb712cf67 HEAD | grep -E '\.test\.ts$' | grep -v live); do p=$(echo $f | cut -d/ -f1-2); (cd $p && bun test ./${f#$p/} > /tmp/o 2>&1; echo "== $f exit $?"; grep -E '^\(fail\)|^ *[0-9]+ (pass|fail)' /tmp/o | head -20); done
(cd packages/envoy && go run -tags testhooks ./cmd/dispatch openapi 2>&1 | grep -v downloading | tail -3; echo "openapi ${PIPESTATUS[0]}"); git status --short -- packages/contracts/schemas packages/envoy | head -5
cd packages/envoy; go vet -tags testhooks ./internal/dispatch/api/issues/... ./internal/dispatch/toolspec/...; echo "== vet $?"
go test -count=1 -tags testhooks ./internal/dispatch/toolspec/... 2>&1 | grep -E '^ *--- FAIL|^(ok|FAIL)'; grep -rln 'dispatch-openapi-v2' --include=*_test.go . | xargs -n1 dirname | sort -u
echo ENDCJ
