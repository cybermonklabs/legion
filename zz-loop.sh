/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "gen:api $?")
git status --short 2>/dev/null | head -5
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsc $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
echo TYPESDONE
cd packages/envoy
go vet -tags testhooks ./... > /tmp/v1 2>&1; echo "vet testhooks $?"; head -12 /tmp/v1 | cut -c1-240
go vet -tags testhooks,twobuild,upkeepbuild ./cmd/... ./internal/dispatch/... > /tmp/v2 2>&1; echo "vet twobuild $?"; head -12 /tmp/v2 | cut -c1-240
(cd ../daemon && go vet -tags e2e ./... > /tmp/v3 2>&1; echo "vet daemon $?"; head -12 /tmp/v3 | cut -c1-240)
echo VETDONE
go run ./cmd/dispatch openapi > /tmp/oa 2>&1; echo "openapi $?"; tail -2 /tmp/oa | cut -c1-200; (cd ../.. && git status --short 2>/dev/null | head -10)
gofmt -l internal cmd ../daemon/internal | head
cd ../..; echo ENDV
(cd packages/contracts && bun run gen:go > /tmp/gg 2>&1; echo "gen:go $?"); git status --short | head -10; (cd packages/envoy && go test -count=1 -tags testhooks ./internal/dispatch/toolspec/... ./internal/dispatch/statements/... 2>&1 | tail -8)
