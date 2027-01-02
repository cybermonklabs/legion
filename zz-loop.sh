set -u
rm -f zz-loop.sh; git config user.email x@x; git config user.name x; git add -A; git commit -qm wt
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -2
(cd packages/contracts && bun run gen:api 2>&1 | tail -3; bun run gen:go 2>&1 | tail -3)
(cd packages/envoy && go mod download 2>&1 | grep -v downloading; go run -tags testhooks ./cmd/dispatch openapi 2>&1 | tail -3; echo "openapi ${PIPESTATUS[0]}")
(cd packages/contracts && bun run gen:api 2>&1 | tail -3)
(cd packages/envoy-client && UPDATE_GOLDEN=1 UPDATE_COMMAND_SURFACE=1 bun test src/__tests__/dispatch-command-surface.test.ts 2>&1 | grep -v "^(pass)" | tail -25)
git status --short | cut -c1-160 | head -40
for p in contracts envoy-client pi-shared pi-envoy pi-legion claude-envoy dispatch proof-editor cipher-client; do [ -d packages/$p ] || continue; echo "== tsc $p"; (cd packages/$p && bun run typecheck 2>&1 | grep -E "error|Error" | cut -c1-260 | head -40); done
echo "== tsc scripts"; grep -q '"typecheck"' package.json && bun run typecheck 2>&1 | grep -E "error" | cut -c1-240 | head -20
for m in envoy daemon; do cd packages/$m; for t in testhooks testhooks,multiprocess e2e; do echo "== vet $m $t"; go vet -tags $t ./... 2>&1 | grep -v '^#\|^go: down' | cut -c1-240 | sort -u | head -40; done; echo "== gofmt"; gofmt -l cmd internal; cd ../..; done
echo "== biome"; bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/envoy-client packages/pi-shared packages/pi-envoy packages/claude-envoy packages/contracts packages/pi-legion packages/dispatch scripts 2>&1 | grep -E "^packages|^scripts|lint/|assist/|Found|format" | sort | uniq -c | sort -rn | head -30
echo "== GAZELLE"; (cd packages/envoy; go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | grep -v "^go: down" | tail -2)
B=$(cd packages/envoy; go env GOPATH)/bin/bazelisk; timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -3 /tmp/gz.txt | cut -c1-300
git add -A -- packages docs scripts; git diff --cached --stat HEAD | tail -30
echo MARKDIFF; git diff --cached --binary HEAD | gzip -9 | base64 -w 1000; echo MARKDIFFEND; $B shutdown >/dev/null 2>&1
