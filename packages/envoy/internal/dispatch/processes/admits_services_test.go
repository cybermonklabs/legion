package processes

import (
	"context"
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
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := tx.Exec(t.Context(), `delete from server_processes where instance::text <> $1`, id); err != nil {
			t.Fatal(err)
		}
		if got, err := AnyAdmitsServices(t.Context(), tx); err != nil || got != admits {
			t.Errorf("%s: with this process alone, AnyAdmitsServices = %t, %v, want %t", when, got, err, admits)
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
	if _, err := database.Pool.Exec(t.Context(), `update server_processes set heartbeat_at = now() - interval '1 hour' where instance::text = $1`, process.ID); err != nil {
		t.Fatal(err)
	}
	want("a process whose heartbeat lapsed", process.ID, false)
}
