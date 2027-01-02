package processes

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAHeartbeatRecordsThatItsProcessAdmitsServicesByNow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	want := func(when, id string, admits bool) {
		t.Helper()
		if got := liveProcess(t, database, id).AdmitsServices; got != admits {
			t.Errorf("%s: admits services = %t, want %t", when, got, admits)
		}
	}
	register := func(instance Instance) *Registration {
		t.Helper()
		registration, err := registerInstance(t, database, instance)
		if err != nil {
			t.Fatal(err)
		}
		return registration
	}

	var admits atomic.Bool
	fake := clocktest.New(time.Now())
	instance := instanceHolding(t, "c1", "K0", fake)
	instance.AdmitsServices = admits.Load
	process := register(instance)
	want("registered before its first answer", process.ID, false)
	admits.Store(true)
	requireLiveAfterHeartbeat(t, database, process.ID, fake, "the process")
	want("the heartbeat after its first answer", process.ID, true)

	instance.Clock = clocktest.New(time.Now())
	want("registered after its first answer", register(instance).ID, true)
	instance.AdmitsServices = nil
	want("a process that serves no API", register(instance).ID, false)
	want("a process of an earlier build", insertEarlierBuildProcess(t, database, 0), false)
}
