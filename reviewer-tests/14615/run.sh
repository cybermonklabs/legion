#!/bin/bash
r=$(cat "$TMPDIR/rev14615r3.path"); e=$r/orders/src/packages/envoy; p=$e/cmd/listener
for v in asis fixed; do
  (cd $e && GOWORK=off go test -c -p 2 -overlay $r/orders/$v.json -o $r/orders/$v.test ./cmd/listener) || { echo "BUILD $v failed"; continue; }
  (cd $p && timeout 400 $r/orders/$v.test -test.run 'TestZZ|TestTesterACI|TestTesterARename|TestALostCIMessage' -test.v > $r/orders/$v.log 2>&1); echo "== $v exit $?"
  grep -E 'zz_r6|^ *--- |panic|SETUP|UNKNOWN' $r/orders/$v.log | cut -c1-240
done
