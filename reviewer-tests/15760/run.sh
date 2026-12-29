cd /legion/scratch/tmp/rev15760/run/packages/daemon; export GOFLAGS=-p=2 GOMEMLIMIT=2GiB GOMAXPROCS=3; o=/legion/scratch/tmp/rev15760c
timeout 500 go test -c -o $o/bridge.test ./internal/claudebridge 2>&1 | tail; timeout 600 go test -c -o $o/launcher.test ./internal/launcher 2>&1 | tail; timeout 300 go test -c -o $o/omp.test ./internal/ompsessions 2>&1 | tail
f() { grep -E '^(---|    ---|PASS|FAIL|ok|panic)|zz_' | grep -vE 'testdb: took' | cut -c1-220; }
echo "== mine, bridge"; (cd internal/claudebridge && timeout 60 $o/bridge.test -test.run 'TestZZ' -test.v 2>&1 | f | grep -E '^---|FAIL|PASS')
echo "== mine, launcher"; (cd internal/launcher && timeout 120 $o/launcher.test -test.run 'TestZZ' -test.v 2>&1 | f)
echo "== keeper's starts and walk"; (cd internal/launcher && timeout 400 $o/launcher.test -test.run 'TestClaudeKeeper|TestNoOrderOfEventsLosesASavedLine|TestTheKeeperWalk|TestAClaudeResume' -test.v > $o/keeper.log 2>&1; echo "exit $?"; grep -cE '^--- PASS' $o/keeper.log; grep -E '^ *--- (FAIL|SKIP)|states and' $o/keeper.log | cut -c1-200)
echo "== ompsessions keeper"; (cd internal/ompsessions && timeout 200 $o/omp.test -test.run 'Keeper' > $o/omp.log 2>&1; echo "exit $?"; tail -3 $o/omp.log | cut -c1-200)
echo "== bridge"; (cd internal/claudebridge && timeout 500 $o/bridge.test > $o/bridge.log 2>&1; echo "exit $?"; grep -E '^ *--- FAIL|^(ok|PASS|FAIL)' $o/bridge.log | head | cut -c1-200)
