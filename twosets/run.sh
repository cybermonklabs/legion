set -uo pipefail; cd packages/envoy; echo "HEAD $(git rev-parse HEAD)"; export GOFLAGS="${GOFLAGS:-} $(./scripts/nats-server-stamp.sh | paste -sd' ')"
W=/work/tmp/twosets; F=internal/roleservice/server/shift.go
go test -c -race -o /work/tmp/race.test -tags natslive,testhooks ./rolescenarios; echo "build race $?"
t() { local n=$1; shift; "$@" > /work/tmp/$n.out 2>&1; echo "== $n exit $?"; grep -E '^ *--- |^ok |^FAIL|^PASS|_test.go:[0-9]+:|^#|DATA RACE|PLANT|panic' /work/tmp/$n.out | grep -vE 'testnats|the log of' | cut -c1-420; }
R='^(TestTheNewServersStop|TestTodaysServersStop)$'
t plain1 go test -tags natslive,testhooks -count=1 -v -timeout 900s -run "$R" ./rolescenarios
t plain2 go test -tags natslive,testhooks -count=1 -v -timeout 900s -run "$R" ./rolescenarios
( cd rolescenarios; t race /work/tmp/race.test -test.v -test.count=1 -test.timeout 900s -test.run "$R" )
for w in native log sends-daemon sends-session; do
  python3 -I $W/plant.py $w $F || { git checkout -q -- internal/roleservice/server; continue; }
  git diff --stat -- internal/roleservice/server | tail -1; go vet ./internal/roleservice/server > /work/tmp/vet-$w.out 2>&1; echo "vet $w $?"; grep -v '^#' /work/tmp/vet-$w.out | head -5
  t fault-$w go test -tags natslive,testhooks -count=1 -v -timeout 900s -run "$R" ./rolescenarios
  git checkout -q -- internal/roleservice/server; git diff --quiet && echo "$w taken out again"
done
