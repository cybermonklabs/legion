#!/usr/bin/env bash
# people-accounts-hub.sh RUN [package...]: the hub's rendering and its tests of the infra module, both build modes.
run=$1; shift; pkgs=${*:-./core}
cd packages/envoy/infra || exit 1
go vet -tags testhooks $pkgs; a=$?
go vet $pkgs; b=$?
if [ $((a + b)) != 0 ]; then echo "every compile error:"; go test -tags testhooks -gcflags=-e -run '^$' $pkgs 2>&1 | grep -E '^[^ ]+\.go:' | sort -u; exit 1; fi
go test -tags testhooks -count=1 -timeout 28m ${run:+-run "$run"} -v $pkgs ${GOLDEN:+-update-step-goldens} > /tmp/hub.log 2>&1; c=$?
grep -E '^(ok|FAIL|--- FAIL|panic| +--- FAIL)|_test.go|Error|expected|actual|Messages|listA|extra' /tmp/hub.log | cut -c1-600 | head -400
grep -E '^--- PASS' /tmp/hub.log | cut -c1-160
grep -c '^=== RUN' /tmp/hub.log
[ -z "$GOLDEN" ] || { echo GOLDEN-BEGIN; gzip -9c core/testdata/authorization-session.golden | base64 -w 180; echo GOLDEN-END; }
[ "$c" = 0 ] || { echo FULL-BEGIN; gzip -9c /tmp/hub.log | base64 -w 180; echo FULL-END; }
echo "vet with testhooks $a, without $b, tests $c"
exit $((a + b + c))
