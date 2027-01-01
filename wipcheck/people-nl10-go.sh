#!/usr/bin/env bash
# people-nl10-go.sh: vet and the whole Go tests of the layout, its reviewed list, its verifier and the hubs' core, with the live tests of native named
say() { grep -vE '\[(DBG|TRC|INF)\]' "$1" | grep -aE '^ *(--- FAIL|FAIL|ok|panic|#)|^--- PASS: Test(EachProgram|ASessionHears|AReportNames|TheNative)|Error|expected|actual|_test.go|^[+-]|Messages|\.go:[0-9]+:[0-9]+' | cut -c1-700 | head -120; }
( cd packages/envoy && go vet -tags testhooks ./natslayout/... ./natsgrant ./topology ./infra/core ) >/tmp/v.log 2>&1; v=$?; say /tmp/v.log; echo "VET_EXIT $v"
( cd packages/envoy && go test -tags testhooks -count=1 ./natslayout/... ) >/tmp/a.log 2>&1; a=$?; say /tmp/a.log; echo "LAYOUT_EXIT $a"
( cd packages/envoy/infra && go test -tags testhooks -count=1 -v -timeout 25m ./core ) >/tmp/b.log 2>&1; b=$?; say /tmp/b.log; echo "CORE_EXIT $b"
( cd packages/envoy/infra && go test -tags testhooks -count=1 -run '^TestTheNativeLayoutRendersItsGolden$' ./core -update-step-goldens ) >/tmp/u.log 2>&1; u=$?; say /tmp/u.log; echo "GOLDENS changed by the render: $(git diff --name-only -- packages/envoy/infra/core/testdata | wc -l)"
exit $((v+a+b+u))
