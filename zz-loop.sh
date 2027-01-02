/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
git add -A; git -c user.name=x -c user.email=x@x commit -qm x
(cd packages/contracts && bun run gen:api > /tmp/ga 2>&1; echo "gen:api $?"; tail -2 /tmp/ga | cut -c1-200; bun run gen:go > /tmp/gg 2>&1; echo "gen:go $?"; tail -2 /tmp/gg | cut -c1-200)
git status --short | head -20
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch; do (cd packages/$p && bun run typecheck > /tmp/o 2>&1; echo "== tsc $p exit $?"; grep error /tmp/o | head -12 | cut -c1-260); done
echo TYPESDONE
cd packages/envoy; go mod download > /dev/null 2>&1
go run -tags testhooks ./cmd/dispatch openapi > /tmp/oa 2>&1; echo "openapi $?"; tail -2 /tmp/oa | cut -c1-200
(cd ../.. && git status --short | head -20; git diff --stat | tail -3)
go vet -tags testhooks ./... > /tmp/v1 2>&1; echo "vet testhooks $?"; grep -v '^#\|^go: down' /tmp/v1 | head -30 | cut -c1-240
go vet -tags testhooks,twobuild,upkeepbuild ./... > /tmp/v2 2>&1; echo "vet twobuild $?"; grep -v '^#\|^go: down' /tmp/v2 | head -20 | cut -c1-240
(cd ../daemon && go vet -tags e2e ./... > /tmp/v3 2>&1; echo "vet daemon e2e $?"; grep -v '^#\|^go: down' /tmp/v3 | head -12 | cut -c1-240)
echo "fmt: $(gofmt -l internal cmd ../daemon/internal ../daemon/cmd 2>/dev/null | head)"
echo VETDONE
g() { local p=$1; shift; go test -count=1 -tags testhooks -timeout 30m $p "$@" > /tmp/g 2>&1; echo "go $p ${*:1:2} exit $?"; grep -E '^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:' /tmp/g | grep -v 'storetest: ' | cut -c1-400 | head -40; }
g ./internal/dispatch/api/tests/access -run 'FailedDelivery|Reason|Tag'
g ./internal/dispatch/api/tests/conversations -run 'TestAnAttemptNumberAReplyNamesAboveTheColumnsRangeIsNotFoundNotAFault'
g ./internal/dispatch/api/tests/rest -run 'TestAnAgentsPostForTheIssuesPeopleStandsWithTheirThreads|TestAMovedPosts|PersonNone'
g ./internal/dispatch/api/tests/routes -run 'ClosedSet|FormerMessage'
cd ../daemon; go test -count=1 -timeout 20m ./internal/daemon -run 'ScratchDispatch|TestAnAutomaticRootClose|TestTheBootsStatusWrite|TestAClose' > /tmp/g 2>&1; echo "daemon scratch exit $?"; grep -E '^ *--- (FAIL|SKIP)|^(ok|FAIL|panic)|_test.go:[0-9]+:' /tmp/g | cut -c1-400 | head -40
cd ../..
t() { (cd $1; shift; bun test --timeout=60000 "$@" > /tmp/t 2>&1; echo "bun $1 exit $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)|^error' /tmp/t | sort | uniq -c | head -30); }
t packages/envoy-client src/__tests__/dispatch-api-routes.test.ts
t packages/envoy-client src
t . scripts/posts-are-comments.test.ts
(cd packages/dispatch; bun run build:contracts > /dev/null 2>&1; timeout 900 bun test --parallel=4 --timeout 60000 --preload ./web/scripts/contributions/preload.ts e2e/stub > /tmp/stub 2>&1; echo "stub $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail|error)|^Ran' /tmp/stub | sort | uniq -c | head -40 | cut -c1-220; grep -a -B2 -A12 'error:' /tmp/stub | head -40 | cut -c1-400)
echo ENDRG1
TOP=$(git rev-parse --show-toplevel); cd $TOP
t packages/pi-legion scripts/skill-scenarios
t packages/pi-shared src
t packages/pi-envoy src
t packages/claude-envoy tests src
/work/bin/rt-npm-cache bun install --frozen-lockfile 2>&1 | tail -1 | cut -c1-80
(cd packages/dispatch && bun run typecheck > /tmp/o 2>&1; echo "== tsc dispatch exit $?"; grep error /tmp/o | cut -c1-200)
cd packages/dispatch; bun run build:contracts > /tmp/bc 2>&1; echo "build:contracts $?"
bun run test:web web/src/features/issue-page/address-target.test.tsx web/src/features/issue-page/threads/thread-address.test.ts > /tmp/w1 2>&1; echo "two tests exit $?"; grep -aE '\(fail\)|^ *[0-9]+ (pass|fail)|error:' /tmp/w1 | head -20
bun run test:web web/src --path-ignore-patterns web/src/app-sign-out.test.tsx > /tmp/w2 2>&1; echo "web suite exit $?"; grep -aE '\(fail\)|^ *[0-9]+ (pass|fail)|^error:|Cannot find' /tmp/w2 | sort | uniq -c | cut -c1-300 | head -60
echo ENDWEB
cd $TOP
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
rm -f zz-loop.sh; git config user.email x@x; git config user.name x; git add -A; git commit -qm x
go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | tail -2
B=$(go env GOPATH)/bin/bazelisk
timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -2 /tmp/gz.txt | cut -c1-300
git status --short | head; git diff | head -60 | cut -c1-200; $B shutdown > /dev/null 2>&1
cd packages/envoy
g() { local n=$1; shift; go test -count=1 -tags testhooks -timeout 30m "$@" > /tmp/g 2>&1; echo "== $n exit $?"; grep -E '^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:' /tmp/g | grep -v 'storetest: ' | cut -c1-400 | head -50; }
g beside ./internal/beside
echo ENDGO
