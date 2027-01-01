#!/usr/bin/env bash
# people-nl4-join.sh: the native golden of the joined tree, then the layout's packages and its callers
say() { grep -vE '\[(DBG|TRC|INF)\]' "$1" | grep -aE '^ *(--- FAIL|FAIL|ok|panic|#)|Error|expected|actual|_test.go|^[+-]|Messages|\.go:[0-9]+:[0-9]+' | cut -c1-700 | head -150; }
( cd packages/envoy && go vet -tags testhooks ./natslayout/... ./natsgrant/... ./topology/... ./infra/... ) >/tmp/v.log 2>&1; v=$?; say /tmp/v.log; echo "VET_EXIT $v"
( cd packages/envoy/infra && go vet -tags testhooks ./core ./gcp ./aws ./staticcensus && go test -tags testhooks -count=1 -run '^TestTheNativeLayoutRendersItsGolden$' ./core -update-step-goldens ) >/tmp/u.log 2>&1; say /tmp/u.log
echo GOLDEN-BEGIN; gzip -9c packages/envoy/infra/core/testdata/authorization-native.golden | base64 -w 180; echo GOLDEN-END; git status --short packages/envoy/infra/core/testdata | head
( cd packages/envoy && go test -tags testhooks -count=1 ./natslayout/... ./natsgrant/... ./topology/... ./natsproof/... ./internal/cipher/config/... ) >/tmp/a.log 2>&1; a=$?; say /tmp/a.log; echo "LAYOUT_EXIT $a"
( cd packages/envoy/infra && go test -tags testhooks -count=1 -timeout 25m ${INFRA_RUN:-} ./core ./gcp ./aws ./staticcensus ) >/tmp/b.log 2>&1; b=$?; say /tmp/b.log; echo "INFRA_EXIT $b"
exit $((v+a+b))
