/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "gen:api $?")
git status --short 2>/dev/null | head -5
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsc $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
cd packages/envoy
go vet -tags testhooks ./... > /tmp/v1 2>&1; echo "vet testhooks $?"; head -12 /tmp/v1 | cut -c1-240
go run ./cmd/dispatch openapi > /tmp/oa 2>&1; echo "openapi $?"; tail -2 /tmp/oa | cut -c1-200; (cd ../.. && git status --short 2>/dev/null | head -10)
go test -tags testhooks ./internal/dispatch/api/tests/issues -run 'Census' -count=1 2>&1 | grep -v "storetest:\|^go: down" | tail -3 | cut -c1-300
go test -tags testhooks ./internal/dispatch/api/tests/delivery -run 'TestFinishedTaskWindow' -count=1 2>&1 | grep -v "storetest:\|^go: down" | tail -3 | cut -c1-300
cd ../..
(cd packages/envoy-client; bun test --timeout=60000 src > /tmp/t 2>&1; echo "envoy-client exit $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)|^error' /tmp/t | sort | uniq -c | head -20)
echo ENDRN
