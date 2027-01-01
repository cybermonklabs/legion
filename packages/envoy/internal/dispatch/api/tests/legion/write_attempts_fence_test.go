//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestEachRunOfADaemonsWriteChecksTheFenceBeforeItCommits(t *testing.T) {
	t.Parallel()
	const key, session = "a-daemon-write-that-runs-again", "ses-of-the-write-that-runs-again"
	for _, write := range []struct {
		name   string
		fault  store.ConflictFault
		raised int64
		checks map[string]int64
	}{
		{
			name:   "the fence is raised between two runs",
			fault:  store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict, Transaction: 1},
			raised: 3,
			checks: map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 1},
		},
		{
			name:   "the check itself meets a deadlock",
			fault:  store.ConflictFault{SQLState: pgerrcode.DeadlockDetected, Place: store.BeforeStatement, Statement: "from legion_fences"},
			checks: map[string]int64{"request/passed": 1, "transaction/passed": 1},
		},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := newFenceRig(t)
			(*api.ServerConflictHookForTest(rig.Served)) = &core.WriteConflictHookForTest{}
			raise := func(epoch int64) {
				requireFenceAnswer(t, "a leader's raise", rig.Serve(rig.raiseBy(t, fenceTestProject, epoch)), fenceTestProject, epoch)
			}
			raise(2)
			(*api.ServerWriteAttemptWaitForTest(rig.Served)) = func() time.Duration {
				if write.raised != 0 {
					raise(write.raised)
				}
				return 0
			}
			request, before := rig.publishRequest(t, fenceTestProject, 2, session, key), rig.checkCounts(t)
			attempts := testserver.MeetConflict(rig.Served, http.MethodPut+" "+request.URL.Path, 1, write.fault)
			response := rig.Serve(request)

			if ran := attempts(); len(ran) != 2 || ran[0].CaseID == "" {
				t.Fatalf("the write ran %d times, want twice with the conflict in the first: %+v", len(ran), ran)
			}
			rig.requireChecksCounted(t, "the write that ran twice", before, write.checks)
			if write.raised != 0 {
				requireFenceRefusal(t, "the run after the raise", response, http.StatusConflict, contracts.StaleEpochCode, "")
				if stored, rows := rig.tester(t, fenceTestProject), rig.keyRows(t, key); stored != "" || rows != 0 {
					t.Errorf("the refused write stored the tester %q and left %d rows of its key, want neither", stored, rows)
				}
				return
			}
			apitest.WantStatus(t, "the run after the deadlock", response, http.StatusOK)
			if stored := rig.tester(t, fenceTestProject); stored != session || !apitest.CommittedAt(t, rig.Database, key) {
				t.Errorf("the write that ran again stored the tester %q (key marked %v), want %q under a marked key",
					stored, apitest.CommittedAt(t, rig.Database, key), session)
			}
		})
	}
}
