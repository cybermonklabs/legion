set -u
cd packages/envoy
o=/tmp/o-cmd.txt; : > $o
go test -tags testhooks -count 1 -timeout 80m -parallel 4 ./cmd/dispatch/ ./cmd/dispatch-seed/ ./internal/dispatch/readiness ./internal/dispatch/graphcensus ./internal/dispatch/graphstore -p 1 > $o 2>&1; echo "exit $?"
echo "refused connections: $(grep -c 'connection refused' $o)"
grep -E '^ *(ok|FAIL|--- FAIL|panic)' $o | cut -c1-230
echo DETAIL; awk '/^=== (RUN|CONT|NAME|PAUSE)/{next} /^ *--- FAIL/{f=14} f>0{print; f--}' $o | cut -c1-420 | head -300
