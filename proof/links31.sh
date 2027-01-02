# Runs inside the Job: the repaired links test 20 times with the race detector, and the store test with the repaired count 5 times.
set -u
cd "$(git rev-parse --show-toplevel)/packages/envoy"
go test -race -tags testhooks -count=20 -v -timeout 20m -run '^TestThousandsOfLinksAreWrittenInSeconds$' ./internal/dispatch/refs > /tmp/out 2>&1; echo "=== links exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail; $(grep -oE 'force_generic_plan \([0-9.]+s\)' /tmp/out | grep -oE '[0-9.]+s' | tr '\n' ' ')"
grep -E '\.go:[0-9]+:[0-9]+|statement timeout' /tmp/out | cut -c1-200 | head -5
go test -race -tags testhooks -count=5 -v -timeout 15m -run '^TestAStepThatGivesItsLocksBackLetsEachWaitingWriteGoFirst$' ./internal/dispatch/store > /tmp/out 2>&1; echo "=== count exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"
