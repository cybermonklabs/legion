package store_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnEarlierBuildsRegistrationIsRefusedWithinItsBoundOnTheClock is the service level of
// TestAnEarlierBuildsRegistrationWaitsForTheGateNoLongerThanItsBound, on the machine's clock:
// behind a transaction of this build that holds the owner lock gate shared, an earlier build's
// registration is refused with 55P03 lock_not_available inside owner_lock_legacy_registration
// within registrationGateBound and three seconds more of the registration's start. That reading
// is a shared runner's load as much as the function's bound, so the row runs only in benchtime's
// timing lane (benchtime.Timing), which CI never opens; every run reads the bound off the function
// itself and holds that the refusal is the function's.
//
// It is a test of store_test, not of store, because benchtime imports store and this package's
// own tests cannot import benchtime; it reaches the scene's helpers through export_test.go.
//
//nolint:paralleltest // it holds the refusal's time on the machine's clock to the function's bound and three seconds more, which the load of the package's parallel tests could push past.
func TestAnEarlierBuildsRegistrationIsRefusedWithinItsBoundOnTheClock(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	s, owner := store.OpenFleetStore(t)
	ctx := context.Background()
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the gate: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, owner); err != nil {
		t.Fatalf("lock the issue's owner, which holds the gate shared: %v", err)
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the registration: %v", err)
	}
	defer conn.Release()
	registered := make(chan error, 1)
	began := time.Now()
	go func() { registered <- store.ArriveAsAnEarlierBuildsRegistration(ctx, t, conn, uuid.NewString()) }()
	err = testwait.Receive(t, "an earlier build's registration behind a transaction holding the gate to be refused at its lock_timeout", registered)
	took := time.Since(began)
	state := store.ReadSQLState(err)
	if !state.Is(pgerrcode.LockNotAvailable) || !strings.Contains(state.PgError().Where, "owner_lock_legacy_registration") {
		t.Fatalf("an earlier build's registration behind a transaction holding the gate ended with %v after %v, want %s lock_not_available inside owner_lock_legacy_registration",
			err, took.Round(time.Millisecond), pgerrcode.LockNotAvailable)
	}
	t.Logf("an earlier build's registration was refused after %v: %s (%s)", took.Round(time.Millisecond), state.PgError().Message, state.PgError().Where)
	if bound := store.RegistrationGateBound + 3*time.Second; took > bound {
		t.Errorf("an earlier build's registration was refused %v after it started, past its bound of %v and three seconds more, %v",
			took.Round(time.Millisecond), store.RegistrationGateBound, bound)
	}
}
