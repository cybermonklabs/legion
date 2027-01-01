#!/usr/bin/env bash
# people-layout-rules.sh: the verifier's rules at native and the live tests of the new servers
cd packages/envoy || exit 1
go vet -tags testhooks ./natslayout/... || exit 1
go test -tags testhooks -count=1 -timeout 15m ./natslayout/... > /tmp/rules.log 2>&1; a=$?
go vet -tags testhooks ./internal/cipher/natscallout; go test -tags testhooks -count=1 -timeout 15m -run 'AtNative|NoSignedUser|NotCarried|Native|Live|Form|Import' ./internal/cipher/natscallout ./natsgrant $(go list ./... | grep natsproof) > /tmp/call.log 2>&1; c=$?
cd infra; go vet -tags testhooks ./core ./gcp ./staticcensus; v=$?
go test -tags testhooks -count=1 -timeout 15m -run 'AtNative$|^TestAReportNamesWho|^TestTheRoleServicesStorageWorks|Native|^TestEachStepRenders|LayoutOfNewServers|^TestTheRender' ./core ./gcp ./staticcensus > /tmp/live.log 2>&1; b=$?
cat /tmp/rules.log /tmp/call.log /tmp/live.log | grep -vE '\[(DBG|TRC|INF|WRN)\]' | grep -vE '^\s*$|^(=== |--- PASS)|Error Trace|^\s+/work/' | cut -c1-6000 | head -500
echo "rules $a, vet $v, live $b, callout $c"
exit $((a + v + b + c))
