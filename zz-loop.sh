set -u
rm -f zz-loop.sh
git config user.email x@x; git config user.name x; git add -A; git commit -qm x
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
(cd packages/envoy && go run -tags testhooks ./cmd/dispatch openapi > /tmp/g 2>&1; echo "openapi $?"; grep -v downloading /tmp/g | tail -3)
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "gen:api $?"; bun run gen:go > /tmp/gg 2>&1; echo "gen:go $?")
git add -A; echo "== generated changes"; git diff --cached --stat | cat
echo "DIFF $(git diff --cached --binary | gzip -9 -c | base64 -w 0)"
echo "TREE $(git write-tree)"
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsc $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
N=713e171738f423410899894f92c3a52349cd4c1d; J=8d4ba9af160d1e41d6e6110aa722e96b4b4972ed
for c in $N $J; do git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git $c 2>&1 | tail -1; done
F=$( (git diff --name-only --diff-filter=d $J; git diff --name-only --diff-filter=d $N) | sort -u | grep -E '\.(ts|tsx|json|js|mjs)$'); echo "biome over $(echo "$F" | wc -l) files"
bunx biome check --diagnostic-level=warn $F > /tmp/o 2>&1; echo "== biome exit $?"; tail -6 /tmp/o | cut -c1-200
cd packages/envoy
echo "== gofmt"; git diff --name-only --diff-filter=d $J -- . | grep '\.go$' | sed 's#^packages/envoy/##' | xargs -d '\n' gofmt -l
go vet -tags testhooks ./internal/... ./cmd/... > /tmp/v 2>&1; echo "== vet exit $?"; grep -v downloading /tmp/v | head -30 | cut -c1-240
T=./internal/dispatch/api/tests
run() { n=$1; shift; s=$SECONDS; go test -count=1 -tags testhooks -timeout 35m "$@" > /tmp/go-$n.log 2>&1; echo "== go $n exit $? in $((SECONDS-s)) s"; grep -aE '^ *--- FAIL|^(ok|FAIL|panic)' /tmp/go-$n.log | sort -u | head -60 | cut -c1-220; grep -aE '[a-z_0-9]+_test\.go:[0-9]+: ' /tmp/go-$n.log | grep -avE 'level=|storetest: ' | head -30 | cut -c1-500; }
run small ./internal/dispatch/apirefusal/... ./internal/dispatch/platform/... ./internal/dispatch/routes/... ./internal/dispatch/api/apicode/... ./internal/dispatch/api/core/... ./internal/dispatch/toolspec/... ./internal/dispatch/goingtools/... ./internal/beside/... ./internal/contracts/...
run routes $T/routes
run rest $T/rest
cd ../envoy-client
sum() { grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail|skip|error)|^error:|^Ran ' "$1" | sort | uniq -c | sort -rn | head -40 | cut -c1-260; }
bun test --timeout=60000 > /tmp/ec 2>&1; echo "== suite envoy-client exit $?"; sum /tmp/ec
cd ../contracts; bun test --timeout=60000 > /tmp/ct 2>&1; echo "== suite contracts exit $?"; sum /tmp/ct
cd ../pi-legion; for f in extensions/legion.test.ts extensions/legion-role-claim.test.ts; do timeout 900 bun test --timeout=60000 ./$f > /tmp/t 2>&1; echo "== $f exit $?"; sum /tmp/t; done
cd ../envoy
run graph $T/graph
run app ./internal/dispatch/app/...
run convo $T/conversations $T/asks $T/checks $T/legion $T/projects $T/access
echo ENDCX2
