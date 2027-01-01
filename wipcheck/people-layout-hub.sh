#!/usr/bin/env bash
# people-layout-hub.sh: the native golden first, then the whole of infra/core against the goldens of the tree, and who else of the infra module reads a step
cd packages/envoy/infra || exit 1
go build ./... || exit 1
pkgs="./core ./gcp ./aws ./provider/... ./staticcensus"
for tags in "-tags testhooks" "" "-tags natslive"; do go vet $tags ./core || exit 1; done
go vet ./gcp ./staticcensus; a=$?
go test -tags testhooks -count=1 -run '^TestTheNativeLayoutRendersItsGolden$' ./core -update-step-goldens 2>&1 | cut -c1-900 | head -60
if [ -f core/testdata/authorization-native.golden ]; then echo GOLDEN-BEGIN; gzip -9c core/testdata/authorization-native.golden | base64 -w 180; echo GOLDEN-END; fi
git -C . status --short core/testdata | head
go test -tags testhooks -count=1 -timeout 28m ./core ./gcp ./staticcensus > /tmp/hub.log 2>&1; c=$?
grep -vE '\[(DBG|TRC|INF)\]' /tmp/hub.log | grep -E '^ *(--- FAIL|FAIL|ok|panic)|Error|expected|actual|_test.go|^[+-]|Messages' | cut -c1-500 | head -300
echo "vet $a, tests $c"
exit $((a + c))
