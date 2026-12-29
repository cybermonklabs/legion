cd /legion/scratch/tmp/rev14615r5/mut/src/packages/envoy; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB GOMAXPROCS=4
for m in asis nowaits always; do o=""; [ $m = asis ] || o="-overlay /legion/scratch/tmp/rev14615r5/mut/m/$m.json"; go test -c $o -o /legion/scratch/tmp/rev14615r5/mut/$m.test ./internal/session 2>&1 | tail -5; done
cd internal/session
for m in asis nowaits always; do echo "== $m"; timeout 170 /legion/scratch/tmp/rev14615r5/mut/$m.test -test.run 'TestNoOrderOfEventsLeavesALossUntold' -test.v > /legion/scratch/tmp/rev14615r5/mut/$m.log 2>&1; echo "exit $?"; grep -E '^ *--- |states|loss|untold' /legion/scratch/tmp/rev14615r5/mut/$m.log | cut -c1-230 | head -14; done
