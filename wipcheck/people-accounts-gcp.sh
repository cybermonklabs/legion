#!/usr/bin/env bash
# people-accounts-gcp.sh: the whole gcp package, and the packages that read the store accounts' words.
cd packages/envoy/infra || exit 1
go vet -tags testhooks ./gcp ./provider || exit 1
go test -tags testhooks -count=1 -timeout 25m -v ./gcp > /tmp/gcp.log 2>&1; a=$?
grep -E '^(--- FAIL|ok|FAIL|panic)|^--- PASS: Test(ProductionRender|CloudConfig|Construct)' /tmp/gcp.log | cut -c1-200
go test -tags testhooks -count=1 -timeout 10m -run 'Digest' -v ./provider > /tmp/prov.log 2>&1; b=$?
grep -vE '^=== ' /tmp/prov.log | cut -c1-400 | sed -n 1,80p
cd ..; go vet -tags testhooks ./natslayout/... ./natsgrant ./internal/cipher/natscallout ./natscensus && go test -tags testhooks -count=1 -timeout 20m ./natslayout/... ./natsgrant ./internal/cipher/natscallout ./natscensus > /tmp/words.log 2>&1; c=$?
grep -E '^(ok|FAIL|panic|--- FAIL| +--- FAIL)|_test.go:|Error|Messages' /tmp/words.log | cut -c1-400 | sed -n 1,120p
[ $((a + b + c)) = 0 ] || { echo FULL-BEGIN; cat /tmp/gcp.log /tmp/prov.log /tmp/words.log | gzip -9c | base64 -w 180; echo FULL-END; }
echo "gcp $a, digest $b, words $c"
exit $((a + b + c))
