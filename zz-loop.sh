rm -f zz-loop.sh; git config user.email x@x; git config user.name x
F="packages/envoy/internal/dispatch/docs/moved_window_marks.go packages/envoy/internal/dispatch/upkeep/message_rows.go packages/envoy/internal/dispatch/startup/started.go packages/envoy/internal/dispatch/store/messagedrop/compare.sql"
T=b78a558e4a0859a9f6c010cc5520cf39c743b813; git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git $T && git checkout -q $T -- $F; echo "== RED with the production files of $T: exit $?"
(cd packages/envoy; go test -count=1 -tags testhooks -timeout 8m -v ./cmd/dispatch -run TestAServerRunsWithoutTheRecordsOfReleaseOnesCopy > /tmp/r.log 2>&1; echo "exit $?"; grep -E "^ *--- (FAIL|PASS)|^(ok|FAIL|panic)|readyz_test\.go:[0-9]+: " /tmp/r.log | grep -v "storetest: " | cut -c1-520 | head -14)
git checkout -q HEAD -- $F; git reset -q; echo "== back on the change: $(git status --short | wc -l) files differ"
cd packages/envoy
echo "== gofmt"; gofmt -l ./cmd/dispatch
echo "== vet testhooks"; go vet -tags testhooks ./cmd/dispatch; echo "exit $?"
echo "== vet"; go vet ./cmd/dispatch; echo "exit $?"
echo "== vet testhooks,multiprocess"; go vet -tags testhooks,multiprocess ./cmd/dispatch; echo "exit $?"
echo "== cmd"; go test -count=1 -timeout 20m -parallel 5 -v -tags testhooks ./cmd/dispatch -run 'ReleaseOnesCopy|TestReadyz|TestAStepOnServer|TestTheStampedHeadAnnounces' > /tmp/o.log 2>&1; echo "exit $?"; echo "passed $(grep -ac '^ *--- PASS' /tmp/o.log) failed $(grep -ac '^ *--- FAIL' /tmp/o.log)"; grep -aE "^ *--- (PASS|FAIL).*(ReleaseOnesCopy|StampedHead)|^(ok|FAIL|panic)|the server logs" /tmp/o.log | cut -c1-400
cat > cmd/dispatch/zz_serve_test.go <<'X'
//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZServe(t *testing.T) {
	db := storetest.Open(t)
	p := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{WebDist: migrateDashboard(t)})
	p.waitHealthy(t)
	waitReadyz(t, p)
	testwait.Pause(5 * time.Second)
	for _, line := range p.serverLines() {
		if line.Level == "ERROR" {
			t.Logf("PROBE nothing dropped: %s", line.Raw)
		}
	}
}
X
echo "== probe: nothing dropped"; go test -count=1 -tags testhooks -v ./cmd/dispatch -run TestZZServe 2>&1 | grep -aE "PROBE|^(ok|FAIL|---)" | cut -c1-400; rm cmd/dispatch/zz_serve_test.go
