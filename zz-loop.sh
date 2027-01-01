set -u
cd packages/envoy
go vet -tags testhooks ./internal/dispatch/api/tests/search ./internal/dispatch/refs/... 2>&1 | tail -5
go test -tags testhooks -count 1 -timeout 25m -parallel 4 ./internal/dispatch/api/tests/search -run 'BeforeTheVectorArmsRun|TestTheKeyFill|KeyFill' > /tmp/o.txt 2>&1; echo "exit $?"
grep -E '^ *--- FAIL|^(ok|FAIL|panic)' /tmp/o.txt | cut -c1-230 | head -40; echo DETAIL; awk '/^ *--- FAIL/{f=8} f>0{print; f--}' /tmp/o.txt | cut -c1-360 | head -60
go test -tags testhooks -count 1 -timeout 25m ./internal/dispatch/refs -run 'Backlink|EdgesSix|BlockRefProbe' 2>&1 | grep -E '^ *--- FAIL|^(ok|FAIL|panic)' | head
