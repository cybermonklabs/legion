set -u
cd packages/envoy; STAMP="$(scripts/nats-server-stamp.sh)"
GOWORK=off go test $STAMP -tags natslive -c -o /tmp/live.test ./cmd/envoy-follow || exit 1
cd cmd/envoy-follow
for at in 1 3; do
  for round in 1 2 3; do
    for p in $(seq $at); do /tmp/live.test -test.run '^TestFollow' -test.parallel=8 -test.v -test.timeout 55s > /tmp/live.$at.$round.$p.log 2>&1 & done; wait
    echo "RESULT $at at once, round $round: $(cat /tmp/live.$at.$round.*.log | grep -- '^--- ' | sed 's/^--- //' | sort | tr '\n' ' ')"
  done
done
for f in $(grep -l -- '^--- FAIL' /tmp/live.*.log); do echo "RESULT == $f"; grep -n '_live_test.go:[0-9]*: [^t]\|gave up' $f | cut -c1-500 | head; done
exit 0
