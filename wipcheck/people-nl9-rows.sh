#!/usr/bin/env bash
# people-nl9-rows.sh: the native golden from the render, the live test, the rows of old mail without their code, then the live row many times under load
say() { grep -vE '\[(DBG|TRC|INF)\]' "$1" | grep -aE '^ *(--- |FAIL|ok|panic|#)|Error|expected|actual|_test.go|^[+-]|Messages|\.go:[0-9]+:[0-9]+' | cut -c1-600 | head -90; }
( cd packages/envoy/infra && go test -tags testhooks -count=1 -run '^TestTheNativeLayoutRendersItsGolden$' ./core -update-step-goldens ) >/tmp/u.log 2>&1; u=$?; say /tmp/u.log; echo "GOLDEN changed by the render: $(git diff --name-only -- packages/envoy/infra/core/testdata | wc -l)"; git diff -- packages/envoy/infra/core/testdata | head -40 | cut -c1-200
( cd packages/envoy && go test -tags testhooks -count=1 ./natslayout/... ./natslevel/... ) >/tmp/a.log 2>&1; a=$?; say /tmp/a.log; echo "LAYOUT_EXIT $a"
( cd packages/envoy/infra && go test -tags testhooks -count=1 -v -timeout 15m -run 'Native|Level' ./core ) >/tmp/b.log 2>&1; b=$?; say /tmp/b.log; echo "LIVE_EXIT $b"
( cd packages/envoy && go test -tags testhooks -count=1 -timeout 20m ./internal/cipher/natscallout ) >/tmp/c.log 2>&1; c=$?; say /tmp/c.log; echo "CALLOUT_EXIT $c"
bash wipcheck/people-nl4-red.sh catchup-store-catchup-store old-mail-that the-read-service-pulls; r=$?; echo "RED_EXIT $r"
bash wipcheck/people-nl4-load.sh "${1:-10}" "${2:-10}" catchup-store-catchup-store; l=$?; echo "LOAD_EXIT $l"
exit $((u+a+b+c+r+l))
