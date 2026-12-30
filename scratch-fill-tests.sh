#!/bin/bash
# The tests of the fill work, then each planted fault with the test that must fail under it.
cd packages/envoy || exit 1
gofmt -l internal/fanout; go vet -tags natslive ./internal/fanout/fanouttest/... || exit 1
bad=0
go test -count=1 ${RACE:-} -skip "^TestPace$" -tags natslive -timeout 15m -v ./internal/fanout/fanouttest/pace/ ./internal/fanout/fanouttest/cmd/pace/ 2>&1 | grep -v 'INFO envoy nats\|^=== ' | cut -c1-900 > /tmp/pace.out; bad=$((bad + PIPESTATUS[0])); grep -v -- '    --- PASS' /tmp/pace.out | tail -90
go test -count=1 ${RACE:-} -tags natslive -timeout 15m -v ./internal/fanout/fanouttest/ 2>&1 | grep -v 'INFO envoy nats\|stores are in memory\|^=== ' | cut -c1-900 > /tmp/f.out; bad=$((bad + PIPESTATUS[0])); grep -v -- '--- PASS' /tmp/f.out | tail -90
fault() {
  local at=internal/fanout/fanouttest/ in=; case "$1" in */*) in=${1%/*}/;; esac; local patch=$at${in}faults/${1##*/}.patch
  patch -s -p1 -d ../.. < $patch || { echo "FAULT $1 does not apply"; bad=$((bad + 1)); return; }
  go test -count=1 -tags natslive -timeout 5m -run "^$2\$" ./$at$in > /tmp/fault.out 2>&1; code=$?
  patch -s -R -p1 -d ../.. < $patch
  if [ $code != 0 ] && grep -qF "$3" /tmp/fault.out; then echo "FAULT $1 is found: $(grep -F "$3" /tmp/fault.out | head -1 | cut -c1-260)"; else echo "FAULT $1 IS NOT FOUND, exit $code"; tail -15 /tmp/fault.out; bad=$((bad + 1)); fi
}
while IFS='|' read -r name case message; do fault "$name" "$case" "$message"; done < ../../scratch-faults.txt
echo "exit $bad"; exit $bad
