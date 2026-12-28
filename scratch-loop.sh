cd packages/envoy
F=internal/roleservice/server/calls_test.go
sed -i 's|^\tfill(t, s, "tester", slowMessages)|&|; s|^\t\tfill(t, s, "tester", slowMessages)|\t\tbegan := time.Now(); fill(t, s, "tester", slowMessages); t.Logf("TIME fill %v", time.Since(began))|' $F
grep -c 'TIME fill' $F
go test -c -o /tmp/srv.test ./internal/roleservice/server; go test -race -c -o /tmp/srvr.test ./internal/roleservice/server; cd internal/roleservice/server
for b in srv srvr; do for n in 1 2; do echo "== $b"; /tmp/$b.test -test.run 'TestNobodyWaits|TestAShiftFollows|TestAFirstPass' -test.v 2>&1 | grep -aE 'TIME|^ *--- |^ok'; done; echo "== $b whole"; /usr/bin/time -v /tmp/$b.test 2>&1 | grep -aE 'PASS|FAIL|Elapsed|Percent'; done
cd ../../..; sed -i 's/sends.SetLimit(32)/sends.SetLimit(256)/' $F; go test -c -o /tmp/srv.test ./internal/roleservice/server; cd internal/roleservice/server; echo "== limit 256"; /tmp/srv.test -test.run 'TestNobodyWaits|TestAShiftFollows|TestAFirstPass' -test.v 2>&1 | grep -aE 'TIME|^ *--- |^ok'
