set -u
H=4e45b3937811a92ed497394a2749de362ea6793b; O=1ecf138ae2483fbf8e52640be4ee692429b1d746; W=/legion/workspaces/cybermonklabs/legion/infra-8612; r=/legion/scratch/tmp/rev15760/run; o=/legion/scratch/tmp/rev15760c
cd $r && git -C $W diff --binary $O $H -- packages/daemon | patch -p1 -s || { echo "patch failed"; exit 1; }
for f in claudebridge/bridge.go claudebridge/orders_test.go claudebridge/native_identity_test.go launcher/claude.go launcher/claude_orders_test.go launcher/claude_start_test.go ompsessions/keeper.go; do git -C $W show $H:packages/daemon/internal/$f | cmp - packages/daemon/internal/$f || exit 1; done; echo "copy equals the commit"
cp /legion/scratch/tmp/rev15760/zz_late_echo_test.go packages/daemon/internal/claudebridge/
cd packages/daemon; export GOFLAGS=-p=2 GOMEMLIMIT=2GiB GOMAXPROCS=3
f() { grep -E '^(---|    ---|PASS|FAIL|panic)' | cut -c1-200; }
timeout 500 go test -c -o $o/b4.test ./internal/claudebridge 2>&1 | tail
echo "== mine, bridge"; (cd internal/claudebridge && timeout 60 $o/b4.test -test.run 'TestZZ' -test.v 2>&1 | f | grep -vE '^    --- PASS')
timeout 600 go test -c -o $o/l4.test ./internal/launcher 2>&1 | tail
echo "== mine, launcher"; (cd internal/launcher && timeout 120 $o/l4.test -test.run 'TestZZ' -test.v 2>&1 | f)
echo "== bridge whole"; (cd internal/claudebridge && timeout 500 $o/b4.test > $o/bridge4.log 2>&1; echo "exit $?"; grep -E '^ *--- FAIL|^(PASS|FAIL)' $o/bridge4.log | head | cut -c1-200)
echo "== keeper's starts and walk"; (cd internal/launcher && timeout 700 $o/l4.test -test.run 'TestClaudeKeeper|TestNoOrderOfEventsLosesASavedLine|TestTheKeeperWalk|TestAClaudeResume|Recreated' -test.v > $o/keeper4.log 2>&1; echo "exit $?"; grep -cE '^--- PASS' $o/keeper4.log; grep -E '^ *--- (FAIL|SKIP)|states and' $o/keeper4.log | cut -c1-200)
