#!/usr/bin/env bash
# people-nl4-go.sh: the layout's packages and its callers, then each new row red without its code
say() { grep -vE '\[(DBG|TRC|INF)\]' "$1" | grep -aE '^ *(--- FAIL|FAIL|ok|panic|#)|Error|expected|actual|_test.go|^[+-]|Messages|\.go:[0-9]+:[0-9]+' | cut -c1-500 | head -120; }
( cd packages/envoy && go vet -tags testhooks ./natslayout/... ./topology/... && go test -tags testhooks -count=1 ./natslayout/... ./topology/... ) >/tmp/a.log 2>&1; a=$?; say /tmp/a.log; echo "LAYOUT_EXIT $a"
( cd packages/envoy/infra && go vet -tags testhooks ./core ./gcp ./staticcensus && go test -tags testhooks -count=1 -timeout 20m ./gcp ./staticcensus ) >/tmp/b.log 2>&1; b=$?; say /tmp/b.log; echo "GCP_EXIT $b"
( cd packages/envoy/infra && go test -tags testhooks -count=1 -timeout 20m -run 'Native|native' ./core ) >/tmp/c.log 2>&1; c=$?; say /tmp/c.log; echo "CORE_NATIVE_EXIT $c"
[ "$((a+b+c))" = 0 ] && { bash "$(dirname "$0")/people-nl4-red.sh"; c=$?; echo "RED_EXIT $c"; }
exit $((a+b+c))
