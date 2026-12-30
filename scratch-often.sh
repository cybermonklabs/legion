#!/bin/bash
# Runs the harness's tests that need no NATS servers many times with race, beside a load on every CPU, to find those that depend on the machine's speed. Run from the repository's root.
cd packages/envoy || exit 1
go test -race -c -o /work/tmp/often ./internal/fanout/fanouttest/ && go test -race -c -o /work/tmp/often-pace ./internal/fanout/fanouttest/pace/ || exit 1
for i in $(seq 6); do (while :; do :; done) & done
(while :; do dd if=/dev/zero of=/work/tmp/load bs=1M count=200 conv=fsync 2>/dev/null; done) &
cd internal/fanout/fanouttest; /work/tmp/often -test.count=15 -test.timeout=25m 2>&1 | grep -v 'INFO envoy nats' | cut -c1-600 | tail -60; a=${PIPESTATUS[0]}
cd pace; /work/tmp/often-pace -test.count=15 -test.skip='^TestPace$' -test.timeout=15m 2>&1 | cut -c1-600 | tail -40; b=${PIPESTATUS[0]}
kill $(jobs -p) 2>/dev/null
echo "often: exit $a $b"; exit $((a + b))
