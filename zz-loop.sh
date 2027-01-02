rm -f zz-loop.sh; git config user.email x@x; git config user.name x; git add -A; git commit -qm wt
run() { n=$1; shift; echo "== $n"; go test -count=1 -tags testhooks -timeout 45m -parallel 5 "$@" > /tmp/o.log 2>&1; echo "exit $?"; tr -d '\026' < /tmp/o.log | grep -E "^ *--- FAIL|^(ok|FAIL|panic)" | sort -u | head -60; tr -d '\026' < /tmp/o.log | grep -E "[a-z_]+_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+: " | grep -vE "storetest: |level=(INFO|WARN|DEBUG)|PROBE|stored texts|control:|KEY FILL|no source moves|takes no common" | cut -c1-900 | sort -u | head -40; }
echo "== gofmt"; gofmt -l packages/envoy | head
cd packages/envoy
echo "== update"; go test -count=1 -tags testhooks ./internal/dispatch/store -run 'TestContentRowSecurityMigrationMatchesRegistry' -update-content-row-security 2>&1 | tail -4 | cut -c1-500
echo "== generate"; (cd internal/dispatch/store && go generate . 2>&1 | grep -v "^go: down" | cut -c1-300 | tail -8)
echo "== openapi"; go run -tags testhooks ./cmd/dispatch openapi 2>&1 | grep -v "^go: down" | cut -c1-300 | tail -3
(cd ../..; git add -A; git diff --cached --stat HEAD | tail -12; echo MARKDIFF; git diff --cached --binary HEAD | gzip -9 | base64 -w 1000; echo MARKDIFFEND)
echo "== vet"; go vet -tags testhooks ./... 2>&1 | grep -v "^#\|^go: down" | cut -c1-240 | sort -u | head -60
echo "== vet twobuild"; go vet -tags twobuild,upkeepbuild,testhooks ./cmd/dispatch/... 2>&1 | grep -v "^#\|^go: down" | cut -c1-240 | sort -u | head -40
run messagedrop ./internal/dispatch/store/messagedrop
run docs ./internal/dispatch/docs
run refs ./internal/dispatch/refs
run digests ./internal/dispatch/api/tests/search -run 'AListForEachKind|ListForEachKind'
run guards ./internal/dispatch/api/tests/issues -run 'Projection|NoMigrationWrites|SourceGuard|ReadByHand|Census'
run seed ./cmd/dispatch-seed
run store ./internal/dispatch/store
