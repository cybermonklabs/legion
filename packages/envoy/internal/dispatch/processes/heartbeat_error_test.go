package processes

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A heartbeat that fails is the registration's heartbeat error until a heartbeat succeeds, so a
// reader that must stop while the registry may not see this process live (the CI repair meter)
// stops at the first failed heartbeat rather than once the row ages past LiveWindow. A heartbeat
// cancelled by the process's own stop is no failure.
func TestAFailedHeartbeatIsTheRegistrationsErrorUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registration := mustRegister(t, database, "c1", "K1")
	if err := registration.HeartbeatErr(); err != nil {
		t.Fatalf("a registration before its first heartbeat has heartbeat error %v, want nil", err)
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if refusal := registration.beat(expired); refusal != nil {
		t.Fatalf("a heartbeat past its deadline refused: %v", refusal)
	}
	if err := registration.HeartbeatErr(); err == nil {
		t.Fatal("a heartbeat that failed left no heartbeat error")
	}
	if refusal := registration.beat(t.Context()); refusal != nil {
		t.Fatalf("a heartbeat refused: %v", refusal)
	}
	if err := registration.HeartbeatErr(); err != nil {
		t.Fatalf("a heartbeat that succeeded left heartbeat error %v, want nil", err)
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()
	_ = registration.beat(stopped)
	if err := registration.HeartbeatErr(); err != nil {
		t.Fatalf("a heartbeat cancelled by the process's stop left heartbeat error %v, want nil", err)
	}
	var none *Registration
	if err := none.HeartbeatErr(); err != nil {
		t.Fatalf("a nil registration has heartbeat error %v, want nil", err)
	}
}
