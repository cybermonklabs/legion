#!/usr/bin/env bash
# people-nl4-short.sh: the tests of `native` in the component and on servers
say() { grep -vE '\[(DBG|TRC|INF)\]' "$1" | grep -aE '^ *(--- |FAIL|ok|panic|#)|Error|expected|actual|_test.go|Messages|\.go:[0-9]+:[0-9]+' | cut -c1-700 | head -120; }
cd packages/envoy/infra
go vet -tags testhooks ./core ./gcp; go test -tags testhooks -count=1 -timeout 10m ./gcp >/tmp/a.log 2>&1; a=$?; say /tmp/a.log
go test -tags testhooks -count=1 -v -timeout 10m -run 'Native' ./core >/tmp/b.log 2>&1; b=$?; say /tmp/b.log
exit $((a+b))
