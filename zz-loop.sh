set -u
rm -f zz-loop.sh
git config user.email x@x; git config user.name x; git add -A; git commit -qm x
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
(cd packages/envoy && go run -tags testhooks ./cmd/dispatch openapi > /tmp/g 2>&1; echo "== openapi exit $?"; grep -v downloading /tmp/g | tail -3)
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "== gen:api exit $?"; bun run gen:go > /tmp/gg 2>&1; echo "== gen:go exit $?")
echo "== status after the generators: $(git status --short | wc -l) paths"; git status --short | head -20; git diff --stat | tail -5
echo "DIFF $(git diff --binary | gzip -9 -c | base64 -w 0)"
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsc $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
(cd packages/envoy
for t in "" testhooks testhooks,twobuild,upkeepbuild; do go vet ${t:+-tags $t} ./... > /tmp/v 2>&1; echo "== vet envoy '$t' exit $?"; grep -v downloading /tmp/v | head -20 | cut -c1-240; done)
(cd packages/daemon && go vet ./... > /tmp/v 2>&1; echo "== vet daemon exit $?"; grep -v downloading /tmp/v | head -20 | cut -c1-240)
echo ENDPART1
A=9d994e0ec04e6a82dffeffdcc28c8842ed5efcd5
git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git $A 2>&1 | tail -1
F=$(git diff --name-only --diff-filter=d $A HEAD | grep -E '\.(ts|tsx|json|jsonc|js|mjs|css)$'); echo "biome over $(echo "$F" | wc -l) files against main $A"
bunx biome check --diagnostic-level=warn --max-diagnostics=60 $F > /tmp/o 2>&1; echo "== biome exit $?"; grep -aE '(lint|format|assist|parse|suppressions)[^ ]* |^(Found|Checked)' /tmp/o | cut -c1-180
echo "== gofmt"; git diff --name-only --diff-filter=d $A HEAD | grep '\.go$' | xargs -d '\n' gofmt -l
cd packages/envoy; T=./internal/dispatch/api/tests
run() { n=$1; shift; s=$SECONDS; go test -count=1 -tags testhooks -timeout 40m "$@" > /tmp/go-$n.log 2>&1; echo "== go $n exit $? in $((SECONDS-s)) s"; grep -aE '^ *--- FAIL|^(ok|FAIL|panic)' /tmp/go-$n.log | sort -u | head -60 | cut -c1-220; grep -aE '[a-z_0-9]+_test\.go:[0-9]+: ' /tmp/go-$n.log | grep -avE 'level=|storetest: ' | head -30 | cut -c1-500; }
run core ./internal/dispatch/api/core/... ./internal/dispatch/api/graph/... ./internal/dispatch/routes/... ./internal/dispatch/apirefusal/... ./internal/dispatch/platform/... ./internal/dispatch/toolspec/... ./internal/dispatch/goingtools/... ./internal/beside/... ./internal/contracts/...
run envoy ./internal/dispatch/envoy/...
run listener ./cmd/listener/...
run routes $T/routes
run convo $T/conversations
run rest $T/rest
run graph $T/graph
echo ENDC3GO
