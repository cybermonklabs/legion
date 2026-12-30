#!/bin/bash
# vet, and the tests of the fan-out packages without the pace play.
cd packages/envoy || exit 1
gofmt -l internal/fanout
go vet ./internal/fanout/... 2>&1 | tail -40; [ ${PIPESTATUS[0]} = 0 ] || exit 1
go vet -tags natslive ./internal/fanout/... 2>&1 | tail -40; [ ${PIPESTATUS[0]} = 0 ] || exit 1
bad=0
go test -count=1 ./internal/fanout/unanswered/ ./internal/fanout/fanouttest/cmd/pace/ 2>&1 | tail -40; bad=$((bad + PIPESTATUS[0]))
go test -count=1 -skip '^TestPace$' ./internal/fanout/fanouttest/pace/ 2>&1 | tail -40; bad=$((bad + PIPESTATUS[0]))
for p in logread state copywrite fanouttest; do
  echo "== $p"
  go test -count=1 $RACE -tags natslive -timeout 15m -v ./internal/fanout/$p/ 2>&1 | grep -v 'INFO envoy nats\|stores are in memory\|^=== ' | cut -c1-900 > /tmp/$p.out; c=${PIPESTATUS[0]}; bad=$((bad + c))
  if [ $c = 0 ]; then grep -E '^ok|noted:|killed n' /tmp/$p.out; else grep -v -- '--- PASS' /tmp/$p.out | tail -120; fi
done
echo "exit $bad"; exit $bad
